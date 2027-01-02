package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ainsel-project/ainsel/services/hub/internal/auditevents"
	"github.com/ainsel-project/ainsel/services/hub/internal/authz"
	"github.com/ainsel-project/ainsel/services/hub/internal/egressrules"
	"github.com/ainsel-project/ainsel/services/hub/internal/personas"
	agentv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	"github.com/ainsel-project/ainsel/shared/api/egress"
	"github.com/ainsel-project/ainsel/shared/auth/oidc"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// memEgressStore is the in-memory egress store testDeps installs.
type memEgressStore struct {
	mu    sync.Mutex
	rules map[string]egressrules.Rule
}

func newMemEgressStore() *memEgressStore {
	return &memEgressStore{rules: map[string]egressrules.Rule{}}
}

func memKey(scope egressrules.Scope, id string) string { return string(scope) + "/" + id }

func (m *memEgressStore) Get(_ context.Context, scope egressrules.Scope, id string) (egressrules.Rule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.rules[memKey(scope, id)]; ok {
		return r, nil
	}
	return egressrules.Rule{List: egress.List{Domains: []string{}, Presets: []string{}}}, nil
}

func (m *memEgressStore) Put(ctx context.Context, scope egressrules.Scope, id string, list egress.List, actor string) error {
	if list.Empty() {
		return m.Delete(ctx, scope, id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules[memKey(scope, id)] = egressrules.Rule{List: list, UpdatedBy: actor}
	return nil
}

func (m *memEgressStore) Delete(_ context.Context, scope egressrules.Scope, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rules, memKey(scope, id))
	return nil
}

// egressGroupStore is the permissive store with one agent filed under one
// group.
type egressGroupStore struct {
	*authz.PermissiveStore
	agent, group string
}

func (s egressGroupStore) GetResourceGroup(_ context.Context, resourceType, name string) (*authz.ResourceGroup, error) {
	if resourceType == "agent" && name == s.agent {
		return &authz.ResourceGroup{ResourceType: resourceType, ResourceName: name, GroupID: s.group}, nil
	}
	return nil, authz.ErrNotFound
}

func (s egressGroupStore) GetGroup(_ context.Context, id string) (*authz.Group, error) {
	return &authz.Group{ID: id, Name: "Team " + id}, nil
}

func egressServer(t *testing.T) (*Server, *recordingAuditStore) {
	t.Helper()
	s := withAgentTokens(fullRouteServer(t))
	s.authzStore = egressGroupStore{PermissiveStore: authz.NewPermissiveStore(), agent: "a-1", group: "g-1"}
	audit := &recordingAuditStore{}
	s.authEvents = audit
	// The full route server's persona stub panics on the agent delete path's
	// persona cleanup; a store over the dead pool just fails it quietly.
	s.personas = personas.NewService(personas.NewStore(deadPool(t)), nil, nil)
	for _, name := range []string{"a-1", "a-2"} {
		if err := s.client.Create(context.Background(), &agentv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.ns},
			Spec:       agentv1alpha1.AgentSpec{ImageRef: agentv1alpha1.AgentImageRef{Name: "img-1"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return s, audit
}

func egressCall(t *testing.T, s *Server, method, path, body string, headers map[string]string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(oidc.ContextWithUser(req.Context(), &oidc.User{Sub: "test-admin", Username: "admin", Roles: []string{"admin"}}))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestEgressLevelsCombineOnTheAgent(t *testing.T) {
	s, audit := egressServer(t)
	for _, put := range []struct{ path, body string }{
		{"/api/v1/egress/platform", `{"domains":["example.org"],"presets":["github"]}`},
		{"/api/v1/groups/g-1/egress", `{"domains":["github.com","example.org"]}`},
		{"/api/v1/agents/a-1/egress", `{"domains":["API.github.com","pypi.org"]}`},
	} {
		if code, body := egressCall(t, s, http.MethodPut, put.path, put.body, nil); code != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", put.path, code, body)
		}
	}

	code, body := egressCall(t, s, http.MethodGet, "/api/v1/agents/a-1/egress", "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET agent egress: %d %s", code, body)
	}
	var view AgentEgressView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if want := []string{"api.github.com", "pypi.org"}; !reflect.DeepEqual(view.Agent.Domains, want) {
		t.Errorf("agent level = %v, want normalized %v", view.Agent.Domains, want)
	}
	if len(view.Groups) != 1 || view.Groups[0].ID != "g-1" || view.Groups[0].Name != "Team g-1" {
		t.Errorf("groups = %+v", view.Groups)
	}
	if want := (egress.Effective{Domains: []string{"api.github.com"}}); !reflect.DeepEqual(view.Effective, want) {
		t.Errorf("effective = %+v, want %+v", view.Effective, want)
	}

	// One audit row per stored change, naming the level.
	var targets []string
	for _, e := range audit.events {
		if e.EventType == auditevents.TypeEgressAllowListChanged {
			targets = append(targets, e.Target)
		}
	}
	if want := []string{"platform", "group:g-1", "agent:a-1"}; !reflect.DeepEqual(targets, want) {
		t.Errorf("audit targets = %v, want %v", targets, want)
	}
}

func TestEgressPutRefusesBadEntries(t *testing.T) {
	s, audit := egressServer(t)
	if code, body := egressCall(t, s, http.MethodPut, "/api/v1/agents/a-1/egress", `{"domains":["pypi.org"]}`, nil); code != http.StatusOK {
		t.Fatalf("seed: %d %s", code, body)
	}
	seeded := len(audit.events)
	for _, body := range []string{
		`{"domains":["https://github.com"]}`,
		`{"domains":["*.github.com"]}`,
		`{"presets":["maven"]}`,
		`not json`,
		// An empty list allows everything, so none of these may clear it.
		`{}`,
		`null`,
		`{"domain":["pypi.org"]}`,
		`{"domains":[],"preset":["github"]}`,
		`{"domains":[]}`,
		`{"presets":[]}`,
		`{"domains":null,"presets":null}`,
		`{"domains":"pypi.org","presets":[]}`,
	} {
		if code, _ := egressCall(t, s, http.MethodPut, "/api/v1/agents/a-1/egress", body, nil); code != http.StatusBadRequest {
			t.Errorf("PUT %s: %d, want 400", body, code)
		}
	}
	if len(audit.events) != seeded {
		t.Errorf("a refused change was audited: %+v", audit.events)
	}
	_, raw := egressCall(t, s, http.MethodGet, "/api/v1/agents/a-1/egress", "", nil)
	var view AgentEgressView
	_ = json.Unmarshal(raw, &view)
	if want := []string{"pypi.org"}; !reflect.DeepEqual(view.Agent.Domains, want) {
		t.Errorf("list after refused changes = %v, want %v", view.Agent.Domains, want)
	}
}

func TestEgressEmptyListClearsTheLevel(t *testing.T) {
	s, _ := egressServer(t)
	egressCall(t, s, http.MethodPut, "/api/v1/agents/a-2/egress", `{"domains":["pypi.org"]}`, nil)
	code, body := egressCall(t, s, http.MethodPut, "/api/v1/agents/a-2/egress", `{"domains":[],"presets":[]}`, nil)
	if code != http.StatusOK {
		t.Fatalf("clear: %d %s", code, body)
	}
	var view AgentEgressView
	_ = json.Unmarshal(body, &view)
	if !view.Effective.AllowAll || len(view.Groups) != 0 {
		t.Errorf("after clearing, a-2 (no group) should allow all: %+v", view)
	}
}

func TestEgressUnknownAgentAndGroup(t *testing.T) {
	s, _ := egressServer(t)
	if code, _ := egressCall(t, s, http.MethodGet, "/api/v1/agents/nope/egress", "", nil); code != http.StatusNotFound {
		t.Errorf("unknown agent: %d, want 404", code)
	}
}

func TestPlatformEgressListsPresets(t *testing.T) {
	s, _ := egressServer(t)
	code, body := egressCall(t, s, http.MethodGet, "/api/v1/egress/platform", "", nil)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	var view PlatformEgressView
	_ = json.Unmarshal(body, &view)
	if len(view.Presets["github"]) == 0 || !view.Platform.Empty() || view.Enforced {
		t.Errorf("view = %+v", view)
	}

	// The hub reports the lists as enforced only when the chart deployed the
	// proxy (HUB_EGRESS_PROXY_ENABLED).
	s.egressEnforced = true
	for _, path := range []string{"/api/v1/egress/platform", "/api/v1/groups/g-1/egress", "/api/v1/agents/a-1/egress"} {
		_, body := egressCall(t, s, http.MethodGet, path, "", nil)
		var v struct{ Enforced bool }
		_ = json.Unmarshal(body, &v)
		if !v.Enforced {
			t.Errorf("%s: enforced = false with the proxy on", path)
		}
	}
}

// The proxy's route answers only to an agent's own token, and only for
// that agent.
func TestInternalAgentEgress(t *testing.T) {
	s, _ := egressServer(t)
	egressCall(t, s, http.MethodPut, "/api/v1/agents/a-1/egress", `{"domains":["pypi.org"]}`, nil)

	code, body := egressCall(t, s, http.MethodGet, egress.InternalPath("a-1"), "", map[string]string{"X-Agent-Token": tokenA1})
	if code != http.StatusOK {
		t.Fatalf("own token: %d %s", code, body)
	}
	var policy egress.AgentPolicy
	if err := json.Unmarshal(body, &policy); err != nil {
		t.Fatal(err)
	}
	if want := (egress.AgentPolicy{Agent: "a-1", Effective: egress.Effective{Domains: []string{"pypi.org"}}}); !reflect.DeepEqual(policy, want) {
		t.Errorf("policy = %+v, want %+v", policy, want)
	}

	for _, tc := range []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"another agent's token", map[string]string{"X-Agent-Token": tokenA2}, http.StatusForbidden},
		{"forged token", map[string]string{"X-Agent-Token": forgedA1}, http.StatusUnauthorized},
		{"shared secret", map[string]string{"X-Internal-Token": "s3cret"}, http.StatusUnauthorized},
		{"nothing", nil, http.StatusUnauthorized},
	} {
		if code, _ := egressCall(t, s, http.MethodGet, egress.InternalPath("a-1"), "", tc.headers); code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, code, tc.want)
		}
	}
}

func TestDeleteAgentDropsItsEgressList(t *testing.T) {
	s, _ := egressServer(t)
	egressCall(t, s, http.MethodPut, "/api/v1/agents/a-2/egress", `{"domains":["pypi.org"]}`, nil)
	if code, body := egressCall(t, s, http.MethodDelete, "/api/v1/agents/a-2", "", nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", code, body)
	}
	rule, _ := s.egress.Get(context.Background(), egressrules.ScopeAgent, "a-2")
	if !rule.Empty() {
		t.Errorf("list survived the agent: %+v", rule)
	}
}
