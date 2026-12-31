package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ainsel-project/ainsel/services/hub/internal/agenttokens"
	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
)

// Agent-facing internal routes and who is calling them (issue #458).
//
// An agent runtime and its MCP sidecars authenticate with the agent's own
// token. The hub reads the agent from the verified token and binds the request
// to it: a path segment, X-Ainsel-Agent header or body field that names a
// different agent is refused, so one agent can no longer fetch another's task,
// write another's logs, read another's chat sessions, or call a plugin as
// another agent.
//
// The shared X-Internal-Token is still accepted on these routes so runtimes
// built before agent tokens keep working. A hub with RequireAgentTokens set
// refuses it here, which is the setting an install switches on once every
// agent image sends its token.

// agentTokenVerifier checks an agent token and returns the agent it belongs
// to. *agenttokens.Verifier implements it.
type agentTokenVerifier interface {
	Verify(ctx context.Context, token string) (string, error)
}

// agentCaller is who called an agent-facing internal route.
type agentCaller struct {
	// agent is the verified agent, empty when the caller used the shared
	// secret (legacy): then nothing about the caller is known beyond "inside
	// the platform", and the request's own agent claim stands.
	agent string
}

// verified reports whether the caller proved which agent it is.
func (c agentCaller) verified() bool { return c.agent != "" }

// allows reports whether the caller may act for the named agent. A legacy
// caller may act for any agent, as before; a verified one only for itself.
func (c agentCaller) allows(name string) bool { return !c.verified() || c.agent == name }

// authenticateAgentREST authenticates an agent-facing REST route: the agent
// token in X-Agent-Token, or — unless agent tokens are required — the shared
// X-Internal-Token. It writes the error response and returns false when the
// caller is not let in.
func (s *Server) authenticateAgentREST(w http.ResponseWriter, r *http.Request) (agentCaller, bool) {
	if token := r.Header.Get(agenttoken.Header); token != "" {
		return s.verifyAgentToken(w, r, token)
	}
	if s.requireAgentTokens {
		httpx.WriteError(w, http.StatusUnauthorized, "agent token required")
		return agentCaller{}, false
	}
	if !s.requireInternalToken(w, r) {
		return agentCaller{}, false
	}
	return agentCaller{}, true
}

// authenticateAgentBearer authenticates an agent-facing MCP route, where the
// credential is the bearer: an agent token, or — unless agent tokens are
// required — the shared secret. Status codes follow the MCP endpoints' own
// contract: 503 when the internal plane is off, 401 for a missing or wrong
// credential.
func (s *Server) authenticateAgentBearer(w http.ResponseWriter, r *http.Request) (agentCaller, bool) {
	provided, ok := internalBearerToken(r.Header.Get("Authorization"))
	if ok {
		if _, isAgentToken := agenttoken.Agent(provided); isAgentToken {
			return s.verifyAgentToken(w, r, provided)
		}
	}
	if s.internalValidateSecret == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, "internal endpoints disabled")
		return agentCaller{}, false
	}
	if s.requireAgentTokens || !ok || !constantTimeEqual(provided, s.internalValidateSecret) {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return agentCaller{}, false
	}
	return agentCaller{}, true
}

func (s *Server) verifyAgentToken(w http.ResponseWriter, r *http.Request, token string) (agentCaller, bool) {
	if s.agentTokens == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "agent tokens not configured")
		return agentCaller{}, false
	}
	agent, err := s.agentTokens.Verify(r.Context(), token)
	if errors.Is(err, agenttokens.ErrInvalid) {
		httpx.WriteError(w, http.StatusUnauthorized, "invalid agent token")
		return agentCaller{}, false
	}
	if err != nil {
		slog.Error("agent token check failed", "error", err)
		httpx.WriteError(w, http.StatusServiceUnavailable, "agent token check unavailable")
		return agentCaller{}, false
	}
	return agentCaller{agent: agent}, true
}

// refuseOtherAgent answers 403 when a verified caller names another agent.
// It returns true when it wrote that response.
func refuseOtherAgent(w http.ResponseWriter, c agentCaller, name string) bool {
	if c.allows(name) {
		return false
	}
	httpx.WriteError(w, http.StatusForbidden, "agent token does not belong to this agent")
	return true
}

// internalAgentName is the agent an /api/internal/agents/<name>/… path is
// about: its first segment.
func internalAgentName(path string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/internal/agents/"), "/")
	return name
}

func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// agentTokensFor is the verifier a server built from deps uses.
func agentTokensFor(deps Deps) agentTokenVerifier {
	if deps.AgentTokens != nil {
		return deps.AgentTokens
	}
	if deps.Client == nil {
		return nil
	}
	return agenttokens.New(deps.Client, deps.Namespace)
}
