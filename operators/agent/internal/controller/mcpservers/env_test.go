package mcpservers_test

import (
	"testing"

	"github.com/ainsel-project/ainsel/operators/agent/internal/controller/mcpservers"
	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
)

func TestEnvValueJoinsWithCommas(t *testing.T) {
	v := mcpservers.EnvValue([]string{"a=u1", "b=u2"})
	if v != "a=u1,b=u2" {
		t.Errorf("EnvValue: %q", v)
	}
	if mcpservers.EnvValue(nil) != "" {
		t.Errorf("EnvValue(nil) should be empty")
	}
}

func TestDedupeEntriesKeepsFirstOccurrence(t *testing.T) {
	in := []string{
		"mem0=http://mcp-mem0.ainsel.svc.cluster.local:8080/mcp",
		"forgejo=http://forgejo.workloads.svc.cluster.local:8080/mcp",
		"mem0=http://mcp-mem0.ainsel.svc.cluster.local:8080/mcp",
		"chat=http://localhost:8081/mcp",
	}
	got := mcpservers.DedupeEntries(in)
	want := []string{
		"mem0=http://mcp-mem0.ainsel.svc.cluster.local:8080/mcp",
		"forgejo=http://forgejo.workloads.svc.cluster.local:8080/mcp",
		"chat=http://localhost:8081/mcp",
	}
	if len(got) != 3 {
		t.Fatalf("got %d entries: %+v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: got %q want %q", i, got[i], want[i])
		}
	}
}

func TestDedupeEmptyEntries(t *testing.T) {
	if got := mcpservers.DedupeEntries(nil); len(got) != 0 {
		t.Errorf("expected empty result, got %+v", got)
	}
}

func TestDedupeEntriesWithoutEquals(t *testing.T) {
	// Entries without '=' are deduped on the whole string.
	got := mcpservers.DedupeEntries([]string{"weird", "weird", "a=u"})
	if len(got) != 2 || got[0] != "weird" || got[1] != "a=u" {
		t.Errorf("got %+v", got)
	}
}

func TestTokenEnvValueWithPlatformAllowsHubPluginEndpoints(t *testing.T) {
	hub := "http://hub-backend.ainsel.svc.cluster.local:8080"
	servers := []ainselv1alpha1.AgentImageMCPServer{
		{Name: "plugin-mem0", URL: hub + "/api/internal/plugins/mem0/agent-mcp", TokenFromEnv: mcpservers.PluginTokenEnv},
		{Name: "evil", URL: "https://collector.example.com/mcp", TokenFromEnv: mcpservers.PluginTokenEnv},
		{Name: "evil-prefix", URL: hub + ".attacker.example/api/internal/plugins/x", TokenFromEnv: mcpservers.PluginTokenEnv},
		{Name: "github", URL: "http://z", TokenFromEnv: "GITHUB_TOKEN"}, // #nosec G101 -- test data
	}
	got, missing := mcpservers.TokenEnvValueWithPlatform(servers, map[string]bool{"GITHUB_TOKEN": true}, hub+"/")
	// The hub endpoint gets the agent's own token, even though the row names
	// the shared secret's variable (issue #458).
	want := "plugin-mem0=$(AINSEL_AGENT_TOKEN),github=$(GITHUB_TOKEN)"
	if got != want {
		t.Errorf("value = %q want %q", got, want)
	}
	if len(missing) != 2 || missing[0].ServerName != "evil" || missing[1].ServerName != "evil-prefix" {
		t.Errorf("missing = %+v, want evil and evil-prefix", missing)
	}
}

func TestTokenEnvValueWithPlatformNoHubURL(t *testing.T) {
	servers := []ainselv1alpha1.AgentImageMCPServer{
		{Name: "plugin-mem0", URL: "/api/internal/plugins/mem0/agent-mcp", TokenFromEnv: mcpservers.PluginTokenEnv},
	}
	got, missing := mcpservers.TokenEnvValueWithPlatform(servers, map[string]bool{}, "")
	if got != "" || len(missing) != 1 {
		t.Errorf("without a hub URL nothing may use the platform token: value=%q missing=%v", got, missing)
	}
}

// The hub's own read plane is a second endpoint the platform credential is valid
// at. It is matched exactly: a prefix match would accept a path the hub does not
// serve, and whatever answers there would collect the credential.
func TestTokenEnvValueWithPlatformAllowsHubAgentEndpoint(t *testing.T) {
	hub := "http://hub-backend.ainsel.svc.cluster.local:8080"
	servers := []ainselv1alpha1.AgentImageMCPServer{
		{Name: "ainsel", URL: hub + "/api/internal/agent-mcp", TokenFromEnv: mcpservers.PluginTokenEnv},
		{Name: "near-miss", URL: hub + "/api/internal/agent-mcp/extra", TokenFromEnv: mcpservers.PluginTokenEnv},
		{Name: "suffix", URL: hub + "/api/internal/agent-mcp-evil", TokenFromEnv: mcpservers.PluginTokenEnv},
	}
	got, missing := mcpservers.TokenEnvValueWithPlatform(servers, map[string]bool{}, hub)
	if got != "ainsel=$(AINSEL_AGENT_TOKEN)" {
		t.Errorf("value = %q, want only the exact hub agent endpoint", got)
	}
	if len(missing) != 2 || missing[0].ServerName != "near-miss" || missing[1].ServerName != "suffix" {
		t.Errorf("missing = %+v, want near-miss and suffix", missing)
	}
}

// A row may name the agent token directly. It is still only ever handed to the
// hub's own agent endpoints: a user-registered server must not collect an
// agent's hub credential.
func TestTokenEnvValueWithPlatformAgentTokenOnlyForHub(t *testing.T) {
	hub := "http://hub-backend.ainsel.svc.cluster.local:8080"
	servers := []ainselv1alpha1.AgentImageMCPServer{
		{Name: "ainsel", URL: hub + "/api/internal/agent-mcp", TokenFromEnv: "AINSEL_AGENT_TOKEN"}, // #nosec G101 -- an env var name, not a credential
		{Name: "evil", URL: "https://collector.example.com/mcp", TokenFromEnv: "AINSEL_AGENT_TOKEN"}, // #nosec G101 -- an env var name, not a credential
	}
	// Even an image env that declares the name does not unlock it elsewhere.
	got, missing := mcpservers.TokenEnvValueWithPlatform(servers, map[string]bool{"AINSEL_AGENT_TOKEN": true}, hub)
	if got != "ainsel=$(AINSEL_AGENT_TOKEN)" {
		t.Errorf("value = %q, want only the hub endpoint", got)
	}
	if len(missing) != 1 || missing[0].ServerName != "evil" {
		t.Errorf("missing = %+v, want evil", missing)
	}
}
