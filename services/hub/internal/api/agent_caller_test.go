package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ainsel-project/ainsel/services/hub/internal/agenttokens"
	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
)

// fakeAgentTokens accepts the tokens it lists, each for its agent.
type fakeAgentTokens map[string]string

func (f fakeAgentTokens) Verify(_ context.Context, token string) (string, error) {
	if agent, ok := f[token]; ok {
		return agent, nil
	}
	return "", agenttokens.ErrInvalid
}

// Well-formed tokens for two agents. The bearer path only treats a value as
// an agent token when it has the full token shape, so fakes must have it too.
var (
	tokenA1 = mustAgentToken("a-1")
	tokenA2 = mustAgentToken("a-2")
)

func mustAgentToken(agent string) string {
	tok, err := agenttoken.New(agent)
	if err != nil {
		panic(err)
	}
	return tok
}

// forgedA1 has a-1's full token shape but not its secret.
var forgedA1 = mustAgentToken("a-1")

// agentTokenServer is the full route stack with the shared secret set and
// two agents' tokens known.
func agentTokenServer(t *testing.T) *Server {
	t.Helper()
	return withAgentTokens(fullRouteServer(t))
}

func withAgentTokens(s *Server) *Server {
	s.internalValidateSecret = "s3cret"
	s.agentTokens = fakeAgentTokens{tokenA1: "a-1", tokenA2: "a-2"}
	return s
}

func callAPI(t *testing.T, s *Server, method, path, body string, headers map[string]string) int {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code
}

// An agent token opens its own agent's task routes and no other's.
func TestInternalTaskGuardAgentToken(t *testing.T) {
	var got string
	inner := func(w http.ResponseWriter, _ *http.Request, agentName string) {
		got = agentName
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"agent": agentName})
	}
	s := withAgentTokens(testServer(t))
	s.routes().HandleFunc("POST /api/internal/agents/{name}/tasks/{id}/ack", s.internalTask(inner))

	if code := callAPI(t, s, http.MethodPost, "/api/internal/agents/a-1/tasks/7/ack", "", map[string]string{"X-Agent-Token": tokenA1}); code != http.StatusOK || got != "a-1" {
		t.Fatalf("own agent: got %d (handler saw %q)", code, got)
	}
	got = ""
	if code := callAPI(t, s, http.MethodPost, "/api/internal/agents/a-2/tasks/7/ack", "", map[string]string{"X-Agent-Token": tokenA1}); code != http.StatusForbidden || got != "" {
		t.Fatalf("other agent: got %d (handler saw %q), want 403", code, got)
	}
	if code := callAPI(t, s, http.MethodPost, "/api/internal/agents/a-1/tasks/7/ack", "", map[string]string{"X-Agent-Token": forgedA1}); code != http.StatusUnauthorized || got != "" {
		t.Fatalf("invalid token: got %d (handler saw %q), want 401", code, got)
	}
}

// The real dispatcher for /api/internal/agents/ binds the path's agent too.
func TestHandleInternalAgentRefusesOtherAgent(t *testing.T) {
	s := agentTokenServer(t)
	for _, path := range []string{
		"/api/internal/agents/a-2/tasks/7",
		"/api/internal/agents/a-2/tasks/7/ack",
		"/api/internal/agents/a-2/tasks/7/nack",
		"/api/internal/agents/a-2/chatgpt-sign-in/x/status",
	} {
		method := http.MethodPost
		if strings.HasSuffix(path, "/7") {
			method = http.MethodGet
		}
		if code := callAPI(t, s, method, path, "", map[string]string{"X-Agent-Token": tokenA1}); code != http.StatusForbidden {
			t.Errorf("%s %s with a-1's token: %d, want 403", method, path, code)
		}
	}
}

func TestTaskLogsAndMessagesBindToTokenAgent(t *testing.T) {
	s := agentTokenServer(t)
	for _, path := range []string{"/api/internal/task-logs", "/api/internal/task-messages"} {
		body := `{"agentName":"a-2","level":"info","role":"assistant","message":"m","content":"c"}`
		if code := callAPI(t, s, http.MethodPost, path, body, map[string]string{"X-Agent-Token": tokenA1}); code != http.StatusForbidden {
			t.Errorf("%s naming a-2 with a-1's token: %d, want 403", path, code)
		}
	}
}

func TestInternalChatSessionsPinnedToTokenAgent(t *testing.T) {
	s := agentTokenServer(t)
	if code := callAPI(t, s, http.MethodGet, "/api/internal/chat/sessions?agent=a-2", "", map[string]string{"X-Agent-Token": tokenA1}); code != http.StatusForbidden {
		t.Fatalf("listing a-2's sessions with a-1's token: %d, want 403", code)
	}
}

func TestAgentMCPEndpointsBindToTokenAgent(t *testing.T) {
	s := agentTokenServer(t)
	s.agentMCPEnabled = true
	for _, path := range []string{"/api/internal/agent-mcp", "/api/internal/plugins/memory/agent-mcp"} {
		// Naming another agent in X-Ainsel-Agent is refused.
		code := callAPI(t, s, http.MethodPost, path, "{}", map[string]string{
			"Authorization":  "Bearer " + tokenA1,
			"X-Ainsel-Agent": "a-2",
		})
		if code != http.StatusForbidden {
			t.Errorf("%s as a-2 with a-1's token: %d, want 403", path, code)
		}
		// A bad agent token is a 401, not a fall-through to the shared secret.
		code = callAPI(t, s, http.MethodPost, path, "{}", map[string]string{
			"Authorization":  "Bearer " + forgedA1,
			"X-Ainsel-Agent": "a-1",
		})
		if code != http.StatusUnauthorized {
			t.Errorf("%s with a forged token: %d, want 401", path, code)
		}
	}
}

// With HUB_REQUIRE_AGENT_TOKENS the shared secret no longer opens agent
// routes; other internal routes (event ingest) are untouched.
func TestRequireAgentTokensRefusesSharedSecret(t *testing.T) {
	s := agentTokenServer(t)
	s.requireAgentTokens = true
	s.agentMCPEnabled = true
	shared := map[string]string{"X-Internal-Token": "s3cret"}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/internal/agents/a-1/tasks/7"},
		{http.MethodPost, "/api/internal/task-logs"},
		{http.MethodPost, "/api/internal/task-messages"},
		{http.MethodGet, "/api/internal/chat/sessions"},
	} {
		if code := callAPI(t, s, tc.method, tc.path, "{}", shared); code != http.StatusUnauthorized {
			t.Errorf("%s %s with the shared secret: %d, want 401", tc.method, tc.path, code)
		}
	}
	for _, path := range []string{"/api/internal/agent-mcp", "/api/internal/plugins/memory/agent-mcp"} {
		code := callAPI(t, s, http.MethodPost, path, "{}", map[string]string{"Authorization": "Bearer s3cret", "X-Ainsel-Agent": "a-1"})
		if code != http.StatusUnauthorized {
			t.Errorf("%s with the shared secret: %d, want 401", path, code)
		}
	}
	// The ingest route is not an agent route: the shared secret still opens
	// it (a 400 for the empty event, not a 401).
	if code := callAPI(t, s, http.MethodPost, "/api/internal/events", "{}", shared); code == http.StatusUnauthorized {
		t.Fatalf("event ingest refused the shared secret: %d", code)
	}
}

// Without the flag the shared secret keeps working, so agent images built
// before agent tokens are not locked out.
func TestSharedSecretStillWorksByDefault(t *testing.T) {
	s := agentTokenServer(t)
	body := `{"agentName":"a-2","level":"bogus"}`
	// 400 for the bad level proves the request got past authentication.
	if code := callAPI(t, s, http.MethodPost, "/api/internal/task-logs", body, map[string]string{"X-Internal-Token": "s3cret"}); code != http.StatusBadRequest {
		t.Fatalf("legacy task log: %d, want 400 (authenticated, then rejected for the level)", code)
	}
}
