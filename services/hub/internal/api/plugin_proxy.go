package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	"github.com/ainsel-project/ainsel/services/hub/internal/plugincreds"
	"github.com/ainsel-project/ainsel/services/hub/internal/pluginctx"
	"github.com/ainsel-project/ainsel/services/hub/internal/pluginmcp"
	"github.com/ainsel-project/ainsel/services/hub/internal/pluginproxy"
	pluginpkg "github.com/ainsel-project/ainsel/shared/api/plugin"
	"github.com/ainsel-project/ainsel/shared/auth/oidc"
)

// servePluginProxy handles requests to /api/v1/plugins/<id>/<surface>/<rest>
// and proxies them to the upstream plugin endpoint.
func (s *Server) servePluginProxy(w http.ResponseWriter, r *http.Request, pluginID string, surface pluginproxy.Surface, escapedRest string) {
	// UI surfaces only support GET and HEAD
	if surface == pluginproxy.SurfaceUI && r.Method != http.MethodGet && r.Method != http.MethodHead {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	ctx := r.Context()

	// Get the plugin CR
	plugin, err := s.availablePlugin(ctx, pluginID)
	if err != nil {
		httpx.WriteError(w, http.StatusNotFound, "plugin not found")
		return
	}

	// Unmarshal the manifest
	var manifest pluginpkg.Manifest
	if err := json.Unmarshal(plugin.Status.Manifest.Raw, &manifest); err != nil {
		httpx.WriteError(w, http.StatusNotFound, "plugin not found")
		return
	}

	// Resolve the upstream path
	upstreamPath, err := pluginproxy.Resolve(&manifest, surface, escapedRest)
	if err != nil {
		if errors.Is(err, pluginproxy.ErrInvalidPath) {
			httpx.WriteError(w, http.StatusBadRequest, "invalid plugin path")
		} else if errors.Is(err, pluginproxy.ErrNoSurface) {
			httpx.WriteError(w, http.StatusNotFound, "plugin not found")
		} else {
			httpx.WriteError(w, http.StatusNotFound, "plugin not found")
		}
		return
	}

	// Pick an endpoint
	endpoint, ok := pluginproxy.PickEndpoint(plugin.Status.VerifiedEndpoints, nil)
	if !ok {
		httpx.WriteError(w, http.StatusServiceUnavailable, "plugin has no verified endpoints")
		return
	}

	// For API and MCP with an authenticated user, mint the credential and
	// context up front so any failure stops the request instead of forwarding
	// it without them. Without a user (dev mode, no auth) nothing is attached.
	var credential, contextHeader string
	var contextToken pluginmcp.TokenFunc
	if surface != pluginproxy.SurfaceUI {
		if u, ok := oidc.FromContext(ctx); ok && u != nil && u.Sub != "" {
			cred, _, err := s.MintUserPluginCredential(ctx, pluginID, u)
			if errors.Is(err, plugincreds.ErrDisabled) {
				httpx.WriteError(w, http.StatusServiceUnavailable, "plugin credentials are not configured")
				return
			}
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal error")
				return
			}
			hdr, err := s.pluginContextHeader(r, u, pluginID, plugin.Spec.ApprovedPermissions)
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal error")
				return
			}
			credential = cred
			contextHeader = hdr

			// The signed companion of the plain context: a plugin at or
			// above pluginApi 1.2 treats it as authentication, so a plugin
			// that opted in but has no signing key is not routed to at all.
			// Anyone else keeps the legacy behaviour — plain headers only —
			// with a warning, so a missing key never takes a 1.1 plugin down.
			tokenFunc, err := s.userContextSigning(ctx, r, u, pluginID, plugin.Spec.ApprovedPermissions)
			if err != nil {
				if errors.Is(err, errPluginContextKeyMissing) && contextTokenRequired(&manifest) {
					httpx.WriteError(w, http.StatusServiceUnavailable, "plugin signing key is not available")
					return
				}
				slog.Warn("plugin context token unavailable, forwarding without it",
					"plugin", pluginID, "error", err)
			} else {
				contextToken = tokenFunc
			}
		}
	}

	// Set up the reverse proxy
	pr := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			// Set the upstream URL - create a new URL if needed
			if pr.Out.URL == nil {
				pr.Out.URL = &url.URL{}
			}
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = endpoint
			pr.Out.URL.Path = upstreamPath
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = r.URL.RawQuery

			// Set Host header to the endpoint
			pr.Out.Host = endpoint

			// Sanitize request headers
			pluginproxy.SanitizeRequestHeaders(pr.Out.Header)

			// Set X-Ainsel-Plugin-Id
			pr.Out.Header.Set("X-Ainsel-Plugin-Id", pluginID)

			// Set X-Ainsel-Forwarded-Prefix
			prefix := fmt.Sprintf("/api/v1/plugins/%s/%s", pluginID, surface)
			pr.Out.Header.Set("X-Ainsel-Forwarded-Prefix", prefix)

			if credential != "" {
				pr.Out.Header.Set("X-Ainsel-Credential", credential)
				pr.Out.Header.Set("X-Ainsel-Context", contextHeader)
			}
			if contextToken != nil {
				if tok := contextToken(pr.In.Context()); tok != "" {
					pr.Out.Header.Set(pluginctx.HeaderContextToken, tok)
				}
			}
		},
		ModifyResponse: func(res *http.Response) error {
			// Remove Set-Cookie headers from upstream
			res.Header.Del("Set-Cookie")

			// Set X-Content-Type-Options: nosniff
			res.Header.Set("X-Content-Type-Options", "nosniff")

			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			httpx.WriteError(w, http.StatusBadGateway, "plugin unreachable")
		},
		FlushInterval: -1,
		Transport:     s.getPluginProxyTransport(),
	}

	pr.ServeHTTP(w, r)
}

// pluginContextHeader builds the X-Ainsel-Context value for a user caller of
// one plugin: the caller's context claims (pluginContextClaims) JSON-marshalled
// and encoded with base64 raw-URL encoding. Every hub path that forwards a
// user's identity to a plugin (the console proxy and the operator MCP tool
// call) builds the header here, so the wire format has a single owner. The
// header is unsigned legacy: it is a hint, not a proof of the caller — the
// proof is X-Ainsel-Context-Token (see plugin_context_token.go).
func (s *Server) pluginContextHeader(r *http.Request, u *oidc.User, pluginID string, permissions []string) (string, error) {
	claims, err := s.pluginContextClaims(r, u, pluginID, permissions)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// pluginContextClaims builds the caller's context claims for one plugin: the
// user context (userPluginContext) with the plugin id and the plugin's
// approved permissions stamped on — nil permissions become an empty list,
// matching the payload the plugins are tested against. The signed token and
// the plain header are both built from these claims, so the two can never
// drift apart.
func (s *Server) pluginContextClaims(r *http.Request, u *oidc.User, pluginID string, permissions []string) (pluginctx.Claims, error) {
	pc, err := s.userPluginContext(r, u)
	if err != nil {
		return pluginctx.Claims{}, err
	}
	claims := pluginctx.Claims{
		PluginID:     pluginID,
		Kind:         pc.Kind,
		Sub:          pc.Sub,
		Username:     pc.Username,
		IsAdmin:      pc.IsAdmin,
		Permissions:  permissions,
		InvocationID: pc.InvocationID,
	}
	if claims.Permissions == nil {
		claims.Permissions = []string{}
	}
	for _, g := range pc.Groups {
		claims.Groups = append(claims.Groups, pluginctx.Group{ID: g.ID, Name: g.Name, Role: g.Role})
	}
	return claims, nil
}

// userPluginContext builds a pluginContextResponse for a user.
// This factors out the logic from handlePluginContext for reuse in the proxy.
func (s *Server) userPluginContext(r *http.Request, u *oidc.User) (pluginContextResponse, error) {
	resp := pluginContextResponse{
		Kind:     plugincreds.KindUser,
		Sub:      u.Sub,
		Username: u.Username,
		IsAdmin:  s.callerIsAdmin(r),
		Groups:   []pluginContextGroup{},
	}

	roles, err := s.authzStore.UserGroupRoles(r.Context(), u.Sub)
	if err != nil {
		return pluginContextResponse{}, err
	}
	for id, role := range roles {
		resp.Groups = append(resp.Groups, pluginContextGroup{
			ID:   id,
			Name: s.groupName(r, id),
			Role: string(role),
		})
	}

	sort.Slice(resp.Groups, func(a, b int) bool { return resp.Groups[a].ID < resp.Groups[b].ID })
	return resp, nil
}

// getPluginProxyTransport returns the lazily-initialized plugin proxy transport.
func (s *Server) getPluginProxyTransport() http.RoundTripper {
	// Once: concurrent first proxy requests must not race on the field.
	s.pluginProxyOnce.Do(func() {
		s.pluginProxyTransport = &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: 5 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: 30 * time.Second,
			MaxIdleConnsPerHost:   16,
		}
	})
	return s.pluginProxyTransport
}
