package api

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/ainsel-project/ainsel/services/hub/internal/plugincreds"
	"github.com/ainsel-project/ainsel/services/hub/internal/pluginctx"
	connectorv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	pluginpkg "github.com/ainsel-project/ainsel/shared/api/plugin"
	"github.com/ainsel-project/ainsel/shared/auth/oidc"
	"github.com/mark3labs/mcp-go/mcp"
)

// pluginTestIssuer is the plugin credential issuer the token tests mint with.
func pluginTestIssuer(t *testing.T) *plugincreds.Issuer {
	t.Helper()
	secret := make([]byte, 32)
	for i := range secret {
		secret[i] = byte(i + 1)
	}
	issuer, err := plugincreds.NewIssuer(secret, 5*time.Minute)
	if err != nil {
		t.Fatalf("new issuer: %v", err)
	}
	return issuer
}

// headerFor returns the named request header of the request that served the
// given JSON-RPC method, "" when no request carried it.
func (f *pluginToolsFixture) headerFor(t *testing.T, method, header string) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	h := ""
	for _, r := range f.requests {
		if r.method == method {
			h = r.header.Get(header)
		}
	}
	return h
}

// The signed caller context: every hub path that attaches X-Ainsel-Credential
// also attaches X-Ainsel-Context-Token, signed with the plugin's own key from
// its key Secret. A plugin at pluginApi >= 1.2 that has no key is not routed
// to at all; a 1.1 plugin keeps the legacy headers with a warning.

// contextTestKey is 32 bytes of deterministic material standing in for the
// operator-generated key.
func contextTestKey(seed byte) []byte {
	m := make([]byte, pluginpkg.MinKeyBytes)
	for i := range m {
		m[i] = seed
	}
	return m
}

// contextKeySecret is the key Secret the operator would have provisioned for
// pluginID, holding material in the current slot.
func contextKeySecret(pluginID string, material []byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pluginpkg.KeySecretName(pluginID),
			Namespace: "test-ns",
			Labels: map[string]string{
				pluginpkg.KeySecretLabel:   "true",
				pluginpkg.KeySecretLabelID: pluginID,
			},
		},
		Data: map[string][]byte{pluginpkg.KeySlotCurrent: material},
	}
}

// proxyPluginCR is the fixture plugin for the proxy tests: Ready, serving an
// API surface under /api, pointing at endpoint, with the given pluginApi.
func proxyPluginCR(t *testing.T, endpoint, pluginAPI string) *connectorv1alpha1.Plugin {
	t.Helper()
	p := pluginToolsPluginCR(t, "mem0", false, endpoint)
	manifest := pluginToolsManifest("mem0")
	manifest.PluginAPI = pluginAPI
	manifest.API = &pluginpkg.APISpec{BasePath: "/api"}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	p.Status.Manifest = &runtime.RawExtension{Raw: raw}
	p.Spec.ApprovedPermissions = []string{"agents:read"}
	return p
}

// withContextKeys wires the hub's key loader onto a test server.
func withContextKeys(s *Server) {
	s.pluginCtxKeys = pluginctx.NewLoader(s.client, s.ns)
}

// TestPluginProxy_StampsSignedContextToken: the console proxy sends the plain
// headers as before and, on top, a token that verifies against the plugin's
// own key and states the same caller.
func TestPluginProxy_StampsSignedContextToken(t *testing.T) {
	var upstreamReq *http.Request
	upstreamSvc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamReq = r
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstreamSvc.Close()

	material := contextTestKey(7)
	p := proxyPluginCR(t, net.JoinHostPort("127.0.0.1",
		strings.Split(upstreamSvc.Listener.Addr().String(), ":")[1]), "1.1")
	s, _ := pluginProxyCredServer(t, p, contextKeySecret("mem0", material))
	withContextKeys(s)
	s.authMW = proxyTestAuthMW(t)

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/plugins/mem0/api/anything", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	tok := upstreamReq.Header.Get(pluginctx.HeaderContextToken)
	if tok == "" {
		t.Fatal("X-Ainsel-Context-Token not stamped")
	}
	if upstreamReq.Header.Get("X-Ainsel-Credential") == "" || upstreamReq.Header.Get("X-Ainsel-Context") == "" {
		t.Fatal("legacy headers must still be sent during the deprecation window")
	}

	key, err := pluginctx.NewKey(material)
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	claims, err := pluginctx.Verify("mem0", tok, []*pluginctx.Key{key})
	if err != nil {
		t.Fatalf("verifying the stamped token with the plugin's key: %v", err)
	}
	if claims.Kind != "user" || claims.Sub != pluginToolsUserSub || claims.Username != pluginToolsUser {
		t.Fatalf("token claims = %+v, want the logged-in user", claims)
	}
}

// TestPluginProxy_OptedInPluginWithoutKeyIsRefused: pluginApi >= 1.2 means
// "I verify tokens", so a plugin that opted in but has no key must not be
// routed to — the hub answers 503 rather than an unauthenticated call.
func TestPluginProxy_OptedInPluginWithoutKeyIsRefused(t *testing.T) {
	upstreamSvc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unreachable upstream must not be called")
	}))
	defer upstreamSvc.Close()

	// Opt the plugin into the signed contract.
	p := proxyPluginCR(t, net.JoinHostPort("127.0.0.1",
		strings.Split(upstreamSvc.Listener.Addr().String(), ":")[1]), "1.2")

	s, _ := pluginProxyCredServer(t, p)
	withContextKeys(s)
	s.authMW = proxyTestAuthMW(t)

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/plugins/mem0/api/anything", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
}

// TestPluginProxy_LegacyPluginWithoutKeyKeepsWorking: a 1.1 plugin with no key
// is still routed to, with the legacy headers and a warning — a missing key
// never takes a pre-token plugin down.
func TestPluginProxy_LegacyPluginWithoutKeyKeepsWorking(t *testing.T) {
	var upstreamReq *http.Request
	upstreamSvc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamReq = r
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstreamSvc.Close()

	p := proxyPluginCR(t, net.JoinHostPort("127.0.0.1",
		strings.Split(upstreamSvc.Listener.Addr().String(), ":")[1]), "1.1")

	s, _ := pluginProxyCredServer(t, p)
	withContextKeys(s)
	s.authMW = proxyTestAuthMW(t)

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/plugins/mem0/api/anything", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if tok := upstreamReq.Header.Get(pluginctx.HeaderContextToken); tok != "" {
		t.Fatalf("legacy plugin got a token without a key: %q", tok)
	}
	if upstreamReq.Header.Get("X-Ainsel-Context") == "" {
		t.Fatal("legacy plugin lost its plain context header")
	}
}

// TestPluginProxy_ClientSuppliedTokenStripped: a client-sent
// X-Ainsel-Context-Token never reaches the plugin — SanitizeRequestHeaders
// removes every X-Ainsel-* header.
func TestPluginProxy_ClientSuppliedTokenStripped(t *testing.T) {
	var upstreamReq *http.Request
	upstreamSvc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamReq = r
		w.WriteHeader(http.StatusOK)
	}))
	defer upstreamSvc.Close()

	material := contextTestKey(9)
	p := proxyPluginCR(t, net.JoinHostPort("127.0.0.1",
		strings.Split(upstreamSvc.Listener.Addr().String(), ":")[1]), "1.1")
	s, _ := pluginProxyCredServer(t, p, contextKeySecret("mem0", material))
	withContextKeys(s)
	s.authMW = proxyTestAuthMW(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/plugins/mem0/api/anything", nil)
	req.Header.Set(pluginctx.HeaderContextToken, "forged.token.value")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	tok := upstreamReq.Header.Get(pluginctx.HeaderContextToken)
	if tok == "" || tok == "forged.token.value" {
		t.Fatalf("upstream token = %q, want the hub-minted one only", tok)
	}
}

// pluginProxyCredServer wires the proxy routes with a credential issuer, the
// given seed objects and an auth middleware that injects the test caller.
func pluginProxyCredServer(t *testing.T, objects ...runtime.Object) (*Server, struct{}) {
	t.Helper()
	s := testServer(t, objects...)
	registerPluginRoutes(s)
	s.pluginCreds = pluginTestIssuer(t)
	return s, struct{}{}
}

func proxyTestAuthMW(t *testing.T) func(http.Handler) http.Handler {
	t.Helper()
	user := &oidc.User{Sub: pluginToolsUserSub, Username: pluginToolsUser}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(oidc.ContextWithUser(r.Context(), user)))
		})
	}
}

// TestPluginToolCall_StampsSignedContextToken: the operator MCP tool-call
// path stamps the same verifiable token the console proxy does, and refuses
// an opted-in plugin that has no key.
func TestPluginToolCall_StampsSignedContextToken(t *testing.T) {
	f := newPluginToolsFixture(t)
	material := contextTestKey(11)
	p := pluginToolsPluginCR(t, "mem0", false, f.endpoint())
	s, _ := pluginToolsTestServer(t, p, contextKeySecret("mem0", material))
	withContextKeys(s)

	rec := doPluginToolsCall(t, s, `{"pluginId":"mem0","tool":"search","arguments":{"query":"q"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	tok := f.headerFor(t, "tools/call", pluginctx.HeaderContextToken)
	if tok == "" {
		t.Fatal("X-Ainsel-Context-Token not stamped on the tool call")
	}
	key, err := pluginctx.NewKey(material)
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	claims, err := pluginctx.Verify("mem0", tok, []*pluginctx.Key{key})
	if err != nil {
		t.Fatalf("verifying the stamped token: %v", err)
	}
	if claims.Kind != "user" || claims.Sub != pluginToolsUserSub {
		t.Fatalf("token claims = %+v, want the logged-in user", claims)
	}
	// The plain context still travels during the deprecation window.
	if f.contextHeader("tools/call") == "" {
		t.Fatal("plain X-Ainsel-Context must still be sent on the tool call")
	}
}

// TestPluginToolCall_OptedInPluginWithoutKeyIsRefused mirrors the proxy's
// 503 rule on the operator MCP path.
func TestPluginToolCall_OptedInPluginWithoutKeyIsRefused(t *testing.T) {
	f := newPluginToolsFixture(t)
	p := pluginToolsPluginCR(t, "mem0", false, f.endpoint())
	manifest := pluginToolsManifest("mem0")
	manifest.PluginAPI = "1.2"
	raw, _ := json.Marshal(manifest)
	p.Status.Manifest = &runtime.RawExtension{Raw: raw}

	s, _ := pluginToolsTestServer(t, p)
	withContextKeys(s)

	rec := doPluginToolsCall(t, s, `{"pluginId":"mem0","tool":"search","arguments":{"query":"q"}}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
}

// TestPluginAgentMCP_StampsAgentContextToken: the agent path carries no plain
// context, so the token is the caller identity — kind agent, the agent's name
// as subject, and the invocation id.
func TestPluginAgentMCP_StampsAgentContextToken(t *testing.T) {
	f := newPluginToolsFixture(t)
	material := contextTestKey(13)
	p := pluginToolsPluginCR(t, agentMCPPlugin, false, f.endpoint())
	s, _ := agentMCPServer(t, p, contextKeySecret(agentMCPPlugin, material))
	withContextKeys(s)

	headers := agentMCPHeaders(agentMCPSecret, agentMCPAgent, agentMCPInvocation)
	cl := agentMCPClient(t, s, headers)

	ctx := t.Context()
	req := mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "search", Arguments: map[string]any{"query": "q"}}}
	res, err := cl.CallTool(ctx, req)
	if err != nil {
		t.Fatalf("tool call: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool result is an error: %+v", res)
	}

	tok := f.headerFor(t, "tools/call", pluginctx.HeaderContextToken)
	if tok == "" {
		t.Fatal("X-Ainsel-Context-Token not stamped on the agent tool call")
	}
	if h := f.headerFor(t, "tools/call", "X-Ainsel-Context"); h != "" {
		t.Fatalf("agent path must not carry the plain context header, got %q", h)
	}
	key, err := pluginctx.NewKey(material)
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	claims, err := pluginctx.Verify(agentMCPPlugin, tok, []*pluginctx.Key{key})
	if err != nil {
		t.Fatalf("verifying the stamped token: %v", err)
	}
	if claims.Kind != "agent" || claims.Sub != "agent:"+agentMCPAgent || claims.InvocationID != agentMCPInvocation {
		t.Fatalf("token claims = %+v, want the agent caller", claims)
	}
	if claims.IsAdmin {
		t.Fatal("isAdmin honoured on an agent-kind token")
	}
}
