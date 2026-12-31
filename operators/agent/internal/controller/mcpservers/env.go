// Package mcpservers formats the MCP server definitions an agent connects to
// into the runtime env values the agent container expects.
package mcpservers

import (
	"fmt"
	"strings"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
)

// MissingEnvEntry pairs an MCP server name with the env-var name it
// references via tokenFromEnv when that env var is not defined on the
// AgentImage. The controller uses this to emit a Warning Event and set
// a Degraded condition on the Agent status.
type MissingEnvEntry struct {
	ServerName string
	EnvVarName string
}

// EnvValue formats the discovered entries into the MCP_SERVERS env value
// format the agent runtime expects: comma-separated "name=url".
func EnvValue(entries []string) string {
	return strings.Join(entries, ",")
}

// DedupeEntries removes duplicate "name=url" entries, keeping the first
// occurrence of each server name. The controller builds MCP_SERVERS from
// several sources (the agent's or its profile's MCP servers, sidecar
// declarations, and the injected chat sidecar); an MCP declared twice would
// otherwise reach the runtime twice and be connected/registered twice.
func DedupeEntries(entries []string) []string {
	seen := make(map[string]bool, len(entries))
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e
		if i := strings.Index(e, "="); i > 0 {
			name = e[:i]
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, e)
	}
	return out
}

// tokenEnvValue builds the MCP_SERVER_TOKENS env-var value as a
// comma-separated "name=$(VAR)" string. Each server whose TokenFromEnv is
// set yields an entry that Kubernetes resolves at container start by
// substituting the env var named TokenFromEnv. Callers must guarantee
// that any referenced env var is defined earlier in the same container's
// env: list (envFrom-loaded vars are not eligible for $(VAR) substitution).
// envNames is the set of env-var names already present on the container; any
// server whose TokenFromEnv is not in that set is skipped and its details
// are returned in `missingEnv` so the caller can surface a Degraded
// condition and emit a Warning Event.
func tokenEnvValue(servers []ainselv1alpha1.AgentImageMCPServer, envNames map[string]bool) (value string, missingEnv []MissingEnvEntry) {
	var parts []string
	for _, s := range servers {
		if s.TokenFromEnv == "" {
			continue
		}
		if !envNames[s.TokenFromEnv] {
			missingEnv = append(missingEnv, MissingEnvEntry{
				ServerName: s.Name,
				EnvVarName: s.TokenFromEnv,
			})
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=$(%s)", s.Name, s.TokenFromEnv))
	}
	return strings.Join(parts, ","), missingEnv
}

// PluginTokenEnv is the platform-injected env var that the hub's own
// agent-facing MCP endpoints authenticate with: the hub's endpoint for a
// plugin's tools, and the hub's endpoint for the platform's own read plane.
const PluginTokenEnv = "HUB_INTERNAL_VALIDATE_SECRET" // #nosec G101 -- an env var name, not a credential

// hubPluginPathPrefix is the path prefix of the hub's per-plugin agent MCP
// endpoints; HubAgentPath is the path of the platform read plane.
const (
	hubPluginPathPrefix = "/api/internal/plugins/"
	HubAgentPath        = "/api/internal/agent-mcp"
)

// isHubAgentEndpointURL reports whether url is one of the hub's own agent
// endpoints: a plugin's agent MCP (<hubURL>/api/internal/plugins/<id>/agent-mcp)
// or the platform read plane (<hubURL>/api/internal/agent-mcp). Only such
// servers may reference PluginTokenEnv: handing the platform secret to any other
// URL would let a user-registered server collect it.
//
// The platform plane is matched exactly rather than by prefix. Its path has no
// sub-structure, so a prefix match would accept a path the hub does not serve
// and hand the credential to whatever answers there.
func isHubAgentEndpointURL(url, hubURL string) bool {
	hubURL = strings.TrimSuffix(hubURL, "/")
	if hubURL == "" {
		return false
	}
	return strings.HasPrefix(url, hubURL+hubPluginPathPrefix) || url == hubURL+HubAgentPath
}

// TokenEnvValueWithPlatform is tokenEnvValue plus one platform exception: a
// server pointing at one of the hub's own agent endpoints authenticates with
// the agent's own token (agenttoken.EnvName, injected on every agent
// container), whether its row names that variable or the older PluginTokenEnv.
// The hub reads the calling agent from that token, so an agent can no longer
// call a plugin or the platform plane as another agent by naming it in
// X-Ainsel-Agent (issue #458). Neither name is an AgentImage env var, and
// neither may be handed to any other URL.
func TokenEnvValueWithPlatform(servers []ainselv1alpha1.AgentImageMCPServer, envNames map[string]bool, hubURL string) (string, []MissingEnvEntry) {
	var parts []string
	var missing []MissingEnvEntry
	for _, s := range servers {
		if (s.TokenFromEnv == PluginTokenEnv || s.TokenFromEnv == agenttoken.EnvName) && isHubAgentEndpointURL(s.URL, hubURL) {
			parts = append(parts, fmt.Sprintf("%s=$(%s)", s.Name, agenttoken.EnvName))
			continue
		}
		if s.TokenFromEnv == agenttoken.EnvName {
			// The agent's hub credential goes to the hub's agent endpoints
			// only: a user-registered server must not collect it.
			missing = append(missing, MissingEnvEntry{ServerName: s.Name, EnvVarName: s.TokenFromEnv})
			continue
		}
		v, m := tokenEnvValue([]ainselv1alpha1.AgentImageMCPServer{s}, envNames)
		if v != "" {
			parts = append(parts, v)
		}
		missing = append(missing, m...)
	}
	return strings.Join(parts, ","), missing
}
