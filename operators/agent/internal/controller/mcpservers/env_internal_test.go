package mcpservers

import (
	"testing"

	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
)

// tokenEnvValue is package-internal (see env.go); its direct tests live
// here in-package. isHubAgentEndpointURL is exercised indirectly through
// TestTokenEnvValueWithPlatform* in env_test.go.

func TestTokenEnvValueEmitsKubernetesVarRefs(t *testing.T) {
	servers := []ainselv1alpha1.AgentImageMCPServer{
		{Name: "forgejo-mcp-server", URL: "http://x", TokenFromEnv: "FORGEJO_PAT"},
		{Name: "example-mcp", URL: "http://y" /* no token */},
		{Name: "github", URL: "http://z", TokenFromEnv: "GITHUB_TOKEN"}, // #nosec G101 -- test data, env var name not a credential
	}
	envNames := map[string]bool{"FORGEJO_PAT": true, "GITHUB_TOKEN": true}
	got, missing := tokenEnvValue(servers, envNames)
	want := "forgejo-mcp-server=$(FORGEJO_PAT),github=$(GITHUB_TOKEN)"
	if got != want {
		t.Errorf("value = %q want %q", got, want)
	}
	if len(missing) != 0 {
		t.Errorf("expected no missing, got %v", missing)
	}
}

func TestTokenEnvValueReportsMissingEnv(t *testing.T) {
	servers := []ainselv1alpha1.AgentImageMCPServer{
		{Name: "forgejo-mcp-server", URL: "http://x", TokenFromEnv: "FORGEJO_PAT"},
	}
	got, missing := tokenEnvValue(servers, map[string]bool{})
	if got != "" {
		t.Errorf("value should be empty when env is missing, got %q", got)
	}
	if len(missing) != 1 {
		t.Fatalf("expected 1 missing entry, got %d: %v", len(missing), missing)
	}
	if missing[0].ServerName != "forgejo-mcp-server" || missing[0].EnvVarName != "FORGEJO_PAT" {
		t.Errorf("missing entry: %+v", missing[0])
	}
}

func TestTokenEnvValueEmptyTokensYieldEmpty(t *testing.T) {
	got, missing := tokenEnvValue(nil, map[string]bool{})
	if got != "" || len(missing) != 0 {
		t.Errorf("expected empty result, got value=%q missing=%v", got, missing)
	}
}
