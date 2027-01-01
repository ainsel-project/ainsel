package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/auditevents"
	"github.com/ainsel-project/ainsel/services/hub/internal/authz"
	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	"github.com/ainsel-project/ainsel/services/hub/internal/plugincreds"
	connectorv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	"github.com/ainsel-project/ainsel/shared/auth/oidc"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// statusCaptureWriter wraps an http.ResponseWriter to capture the status code
type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

// WriteHeader captures the status code
func (w *statusCaptureWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Flush passes through to the wrapped writer so streaming handlers keep
// working behind the audit wrapper.
func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap exposes the wrapped writer to http.ResponseController, which then
// reaches Hijack, deadlines and the rest without this type re-implementing them.
func (w *statusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// PluginCaller describes the authenticated plugin caller and their effective
// permissions/groups. The type lives in plugincreds so the DB-backed
// registry guards (personas, MCP servers, skills) can read it from a request
// context without importing this package.
type PluginCaller = plugincreds.Caller

// PluginCallerFrom retrieves the PluginCaller from the request context
func PluginCallerFrom(ctx context.Context) (*PluginCaller, bool) {
	return plugincreds.CallerFrom(ctx)
}

// PluginCredentialChain recognises a plugin credential on any request and
// handles it without falling through to the caller-authenticating chain. A
// request whose bearer token does not look like a plugin credential goes to the
// fallback chain unchanged. The chain enforces:
// - Token verification (401 if invalid)
// - Plugin CR exists and is Ready (401 if missing/disabled/not ready, 503 on other errors)
// - Effective permissions = token permissions ∩ current spec.approvedPermissions
// - Effective groups (for plugin kind) = current spec.groupAccess, re-read per request (#440)
// - Route gate (403 if not available or permission lacks)
// - User kind only: disabledGuard
// - Audit write requests
//
// It is a value built by NewPluginCredentialChain rather than a Server method
// because the auth chain is composed before the server it terminates in (see
// Deps). issuer may be nil: HUB_PLUGIN_CREDENTIAL_SECRET is a deployment mode,
// and a chain with no issuer rejects every credential rather than being absent
// from the chain.
type PluginCredentialChain struct {
	issuer *plugincreds.Issuer
	client client.Client
	ns     string
	audit  authEventsStore
}

// NewPluginCredentialChain builds the chain. client and ns are what the Plugin
// CR lookup needs; audit records plugin API writes and rejections.
func NewPluginCredentialChain(issuer *plugincreds.Issuer, c client.Client, ns string, audit authEventsStore) *PluginCredentialChain {
	return &PluginCredentialChain{issuer: issuer, client: c, ns: ns, audit: audit}
}

// Middleware wraps the caller-authenticating chain. disabledGuard runs inside it
// for user-kind callers only.
func (p *PluginCredentialChain) Middleware(disabledGuard, fallback func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Check for plugin credential bearer token
			token := bearerToken(r.Header.Get("Authorization"))
			if !plugincreds.LooksLike(token) {
				fallback(next).ServeHTTP(w, r)
				return
			}

			// Plugin credential: handle it here and never reach fallback
			p.handle(w, r, next, disabledGuard, token)
		})
	}
}

// PluginCredentialMiddleware is the Server-bound form of
// PluginCredentialChain.Middleware, for tests that assemble a Server by hand.
// Production wiring builds the chain before the server exists (see Deps).
//
// The chain is built inside the returned middleware rather than here, so a test
// that assembles the server and only then sets an issuer is still honoured: the
// Server-bound form keeps the late binding the setter-based wiring had.
func (s *Server) PluginCredentialMiddleware(disabledGuard, fallback func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			chain := NewPluginCredentialChain(s.pluginCreds, s.client, s.ns, s.authEvents)
			chain.Middleware(disabledGuard, fallback)(next).ServeHTTP(w, r)
		})
	}
}

// handle verifies and processes one plugin credential request.
func (p *PluginCredentialChain) handle(w http.ResponseWriter, r *http.Request, next http.Handler, disabledGuard func(http.Handler) http.Handler, token string) {
	// Verify token
	if p.issuer == nil {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	claims, err := p.issuer.Verify(token)
	if err != nil {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	// Load Plugin CR
	ctx := r.Context()
	var plugin connectorv1alpha1.Plugin
	pluginKey := types.NamespacedName{Name: claims.PluginID, Namespace: p.ns}
	if err := p.client.Get(ctx, pluginKey, &plugin); err != nil {
		if apierrors.IsNotFound(err) {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		httpx.WriteError(w, http.StatusServiceUnavailable, "service unavailable")
		return
	}

	// Check: disabled
	if plugin.Spec.Disabled {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	// Check: Ready condition
	if !meta.IsStatusConditionTrue(plugin.Status.Conditions, connectorv1alpha1.PluginConditionReady) {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	// Compute effective permissions: token ∩ current approvals
	effectivePerms := intersect(claims.Permissions, plugin.Spec.ApprovedPermissions)

	// Compute effective groups. A plugin's background identity acts for the
	// groups its live spec.groupAccess names, not the ones copied into the
	// token at mint: otherwise a group added after the mint stays invisible
	// until the token expires (#440), while a removed one drops out at once.
	// Agent and user credentials keep their claims (an agent its owning
	// group; groupAccess only governs the plugin's own background identity).
	effectiveGroups := claims.Groups
	if claims.Kind == plugincreds.KindPlugin {
		effectiveGroups = pluginGroupGrants(plugin.Spec.GroupAccess)
	}

	// Set up request context
	ctx = r.Context()

	// Create oidc.User for context
	oidcUser := &oidc.User{
		Sub:      claims.Sub,
		Username: claims.Username,
		Roles:    []string{},
	}
	if claims.Kind == plugincreds.KindUser && claims.Admin {
		oidcUser.Roles = []string{"admin"}
	}
	ctx = oidc.ContextWithUser(ctx, oidcUser)
	ctx = oidc.ContextWithToken(ctx, token)

	// Set PluginCaller
	pc := &PluginCaller{
		PluginID:     claims.PluginID,
		Kind:         claims.Kind,
		Sub:          claims.Sub,
		Username:     claims.Username,
		Permissions:  effectivePerms,
		Groups:       effectiveGroups,
		InvocationID: claims.InvocationID,
	}
	ctx = plugincreds.WithCaller(ctx, pc)

	// For agent and plugin kinds, set the principal (no groups for agent, groups from spec for plugin/agent)
	if claims.Kind == plugincreds.KindAgent || claims.Kind == plugincreds.KindPlugin {
		groups := make(map[string]authz.GroupRole)
		for _, g := range effectiveGroups {
			groups[g.ID] = authz.GroupRole(g.Role)
		}
		principal := &authz.Principal{
			Sub:    claims.Sub,
			Kind:   claims.Kind,
			Groups: groups,
		}
		ctx = authz.WithPrincipal(ctx, principal)
	}

	r = r.WithContext(ctx)

	// Route gate: check if this route is available
	perm, always, ok := RoutePermission(r.Method, r.URL.Path)
	if !ok {
		httpx.WriteError(w, http.StatusForbidden, "route not available to plugin credentials")
		return
	}

	// Check permission (unless always allowed)
	if !always && !contains(effectivePerms, perm) {
		httpx.WriteError(w, http.StatusForbidden, fmt.Sprintf("plugin lacks permission %s", perm))
		return
	}

	// Wrap response writer to capture status code for audit logging
	wrappedWriter := &statusCaptureWriter{ResponseWriter: w}

	// For user kind, apply disabled guard
	if claims.Kind == plugincreds.KindUser {
		disabledGuard(next).ServeHTTP(wrappedWriter, r)
	} else {
		// For agent/plugin kinds, call next directly (they skip passwordChangeGate anyway)
		next.ServeHTTP(wrappedWriter, r)
	}

	// Audit non-GET/HEAD writes
	if !isReadMethod(r.Method) {
		target := fmt.Sprintf("%s %s %s", claims.PluginID, r.Method, r.URL.Path)
		outcome := auditevents.OutcomeSuccess
		if wrappedWriter.status >= 400 {
			outcome = auditevents.OutcomeFailure
		}
		writeAuthEvent(context.WithoutCancel(r.Context()), p.audit, r, auditevents.TypePluginAPIWrite, claims.Sub, target, outcome)
	}
}

// MintUserPluginCredential mints a user-kind plugin credential.
// Returns token, expiration, error. Checks that the plugin is enabled and Ready.
func (s *Server) MintUserPluginCredential(ctx context.Context, pluginID string, u *oidc.User) (string, time.Time, error) {
	if s.pluginCreds == nil {
		return "", time.Time{}, plugincreds.ErrDisabled
	}

	plugin, err := s.availablePlugin(ctx, pluginID)
	if err != nil {
		return "", time.Time{}, err
	}

	if u == nil || u.Sub == "" {
		return "", time.Time{}, errors.New("no user")
	}
	admin := false
	if admin, err = s.authzChecker.IsAdmin(ctx, u.Sub); err != nil {
		return "", time.Time{}, err
	}

	claims := plugincreds.Claims{
		PluginID:    pluginID,
		Kind:        plugincreds.KindUser,
		Sub:         u.Sub,
		Username:    u.Username,
		Admin:       admin,
		Permissions: plugin.Spec.ApprovedPermissions,
		Groups:      nil,
	}

	return s.pluginCreds.Issue(claims)
}

// MintAgentPluginCredential mints an agent-kind plugin credential.
// Returns token, expiration, error. Checks that the plugin is enabled and Ready.
func (s *Server) MintAgentPluginCredential(ctx context.Context, pluginID, agentName, invocationID string) (string, time.Time, error) {
	if s.pluginCreds == nil {
		return "", time.Time{}, plugincreds.ErrDisabled
	}

	plugin, err := s.availablePlugin(ctx, pluginID)
	if err != nil {
		return "", time.Time{}, err
	}

	// Get agent's owning group
	var groups []plugincreds.GroupGrant
	rg, err := s.authzStore.GetResourceGroup(ctx, "agent", agentName)
	switch {
	case err == nil && rg != nil && rg.GroupID != "":
		groups = []plugincreds.GroupGrant{{ID: rg.GroupID, Role: string(authz.RoleReader)}}
	case err != nil && !errors.Is(err, authz.ErrNotFound):
		return "", time.Time{}, err
	}

	claims := plugincreds.Claims{
		PluginID:     pluginID,
		Kind:         plugincreds.KindAgent,
		Sub:          "agent:" + agentName,
		Permissions:  plugin.Spec.ApprovedPermissions,
		Groups:       groups,
		InvocationID: invocationID,
	}

	return s.pluginCreds.Issue(claims)
}

// MintPluginBackgroundCredential mints a plugin-kind plugin credential for background operations.
// Returns token, expiration, error. Checks that the plugin is enabled and Ready.
func (s *Server) MintPluginBackgroundCredential(ctx context.Context, pluginID string) (string, time.Time, error) {
	if s.pluginCreds == nil {
		return "", time.Time{}, plugincreds.ErrDisabled
	}

	plugin, err := s.availablePlugin(ctx, pluginID)
	if err != nil {
		return "", time.Time{}, err
	}

	// The groups are recorded in the token for plugins that read their own
	// claims, but the hub does not trust them: every request re-reads
	// spec.groupAccess (see PluginCredentialChain.handle).
	claims := plugincreds.Claims{
		PluginID:    pluginID,
		Kind:        plugincreds.KindPlugin,
		Sub:         "plugin:" + pluginID,
		Permissions: plugin.Spec.ApprovedPermissions,
		Groups:      pluginGroupGrants(plugin.Spec.GroupAccess),
	}

	return s.pluginCreds.Issue(claims)
}

// errPluginUnavailable is returned by the mint helpers when the plugin is
// missing, disabled, or not Ready.
var errPluginUnavailable = errors.New("plugin not available")

// availablePlugin loads the Plugin CR and requires it to be enabled and Ready.
func (s *Server) availablePlugin(ctx context.Context, pluginID string) (*connectorv1alpha1.Plugin, error) {
	var plugin connectorv1alpha1.Plugin
	if err := s.client.Get(ctx, types.NamespacedName{Name: pluginID, Namespace: s.ns}, &plugin); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errPluginUnavailable
		}
		return nil, err
	}
	if plugin.Spec.Disabled || !meta.IsStatusConditionTrue(plugin.Status.Conditions, connectorv1alpha1.PluginConditionReady) {
		return nil, errPluginUnavailable
	}
	return &plugin, nil
}

// bearerToken extracts a bearer token, matching the scheme case-insensitively
// like the other auth middlewares.
func bearerToken(header string) string {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}

// Helper functions

// intersect returns the intersection of two string slices
func intersect(a, b []string) []string {
	var result []string
	for _, s := range a {
		for _, t := range b {
			if s == t {
				result = append(result, s)
				break
			}
		}
	}
	return result
}

// pluginGroupGrants is a plugin background identity's groups: every group in
// spec.groupAccess, with the writer role.
func pluginGroupGrants(groupAccess []string) []plugincreds.GroupGrant {
	var grants []plugincreds.GroupGrant
	for _, gid := range groupAccess {
		grants = append(grants, plugincreds.GroupGrant{ID: gid, Role: string(authz.RoleWriter)})
	}
	return grants
}

// contains checks if a string is in a slice
func contains(slice []string, s string) bool {
	for _, item := range slice {
		if item == s {
			return true
		}
	}
	return false
}

// isReadMethod returns true for GET/HEAD requests
func isReadMethod(method string) bool {
	return method == "GET" || method == "HEAD"
}
