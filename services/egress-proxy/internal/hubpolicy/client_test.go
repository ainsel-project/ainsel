package hubpolicy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
	"github.com/ainsel-project/ainsel/shared/api/egress"
)

func token(t *testing.T, agent string) string {
	t.Helper()
	tok, err := agenttoken.New(agent)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// fakeHub answers for the tokens it knows, like the hub's internal route.
func fakeHub(t *testing.T, known map[string]egress.AgentPolicy, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		p, ok := known[r.Header.Get(agenttoken.Header)]
		if !ok {
			http.Error(w, "invalid agent token", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != egress.InternalPath(p.Agent) {
			http.Error(w, "wrong path "+r.URL.Path, http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(p)
	}))
}

func TestPolicyCachesAnswers(t *testing.T) {
	tok := token(t, "a-1")
	var calls atomic.Int32
	hub := fakeHub(t, map[string]egress.AgentPolicy{tok: {Agent: "a-1", Effective: egress.Effective{Domains: []string{"pypi.org"}}}}, &calls)
	defer hub.Close()
	c := New(hub.URL, hub.Client(), time.Minute)
	now := time.Now()
	c.now = func() time.Time { return now }

	for range 3 {
		p, err := c.Policy(context.Background(), tok)
		if err != nil || p.Agent != "a-1" || !p.Allows("files.pypi.org") || p.Allows("github.com") {
			t.Fatalf("policy = %+v, %v", p, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("hub asked %d times, want 1", calls.Load())
	}
	now = now.Add(2 * time.Minute)
	if _, err := c.Policy(context.Background(), tok); err != nil || calls.Load() != 2 {
		t.Fatalf("after the ttl: err %v, calls %d, want a second ask", err, calls.Load())
	}
}

func TestPolicyRejects(t *testing.T) {
	var calls atomic.Int32
	hub := fakeHub(t, nil, &calls)
	defer hub.Close()
	c := New(hub.URL, hub.Client(), time.Minute)

	if _, err := c.Policy(context.Background(), "not-a-token"); !errors.Is(err, ErrUnauthorized) || calls.Load() != 0 {
		t.Fatalf("malformed token: %v, %d hub calls (want none)", err, calls.Load())
	}
	tok := token(t, "a-1")
	if _, err := c.Policy(context.Background(), tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unknown token: %v", err)
	}
	if _, err := c.Policy(context.Background(), tok); !errors.Is(err, ErrUnauthorized) || calls.Load() != 1 {
		t.Fatalf("a refused token is asked again at once: %v, %d calls", err, calls.Load())
	}
}

func TestPolicyFailsClosedWhenTheHubIsDown(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer hub.Close()
	c := New(hub.URL, hub.Client(), time.Minute)
	_, err := c.Policy(context.Background(), token(t, "a-1"))
	if err == nil || errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want an unavailable error", err)
	}
}

func TestPolicyRefusesAnAnswerForAnotherAgent(t *testing.T) {
	tok := token(t, "a-1")
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(egress.AgentPolicy{Agent: "a-2", Effective: egress.Effective{AllowAll: true}})
	}))
	defer hub.Close()
	if _, err := New(hub.URL, hub.Client(), time.Minute).Policy(context.Background(), tok); err == nil {
		t.Fatal("accepted another agent's policy")
	}
}
