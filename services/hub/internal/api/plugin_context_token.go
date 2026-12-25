package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/plugincreds"
	"github.com/ainsel-project/ainsel/services/hub/internal/pluginctx"
	"github.com/ainsel-project/ainsel/services/hub/internal/pluginmcp"
	pluginpkg "github.com/ainsel-project/ainsel/shared/api/plugin"
	"github.com/ainsel-project/ainsel/shared/auth/oidc"
)

// contextTokenMinimumAPI is the pluginApi version from which a plugin is
// considered to verify X-Ainsel-Context-Token: a plugin at or above it must
// not be routed to without a signed context, because it treats the token as
// authentication.
const contextTokenMinimumAPI = "1.2"

// errPluginContextKeyMissing marks the "the plugin has no signing key" case
// so the routing paths can apply the opt-in rule (503 for pluginApi >= 1.2,
// warning-only before that).
var errPluginContextKeyMissing = errors.New("plugin context signing key is missing")

// contextTokenRequired reports whether a plugin's manifest opts into the
// signed caller context. An unparsable pluginApi is treated as not opted in:
// the compatibility check upstream already rejects manifests it cannot parse.
func contextTokenRequired(manifest *pluginpkg.Manifest) bool {
	if manifest == nil {
		return false
	}
	ok, err := pluginpkg.AtLeast(manifest.PluginAPI, contextTokenMinimumAPI)
	return err == nil && ok
}

// pluginContextToken signs the caller-context token for one plugin. It
// reports pluginctx.ErrNoKey when the plugin has no usable signing key.
func (s *Server) pluginContextToken(ctx context.Context, pluginID string, claims pluginctx.Claims) (string, error) {
	if s.pluginCtxKeys == nil {
		return "", pluginctx.ErrNoKey
	}
	keys, err := s.pluginCtxKeys.Keys(ctx, pluginID)
	if err != nil {
		return "", err
	}
	now := time.Now()
	key := keys.SignKey(now)
	if key == nil {
		return "", pluginctx.ErrNoKey
	}
	return pluginctx.Sign(pluginID, claims, key, now)
}

// agentContextClaims is the claim set for the agent MCP path: the hub's own
// statement that the agent runtime's call reached the plugin as the named
// agent, with the invocation id so the plugin can bind it back.
func agentContextClaims(pluginID, agentName, invocationID string) pluginctx.Claims {
	return pluginctx.Claims{
		PluginID:     pluginID,
		Kind:         plugincreds.KindAgent,
		Sub:          "agent:" + agentName,
		InvocationID: invocationID,
	}
}

// backgroundContextClaims is the claim set for a call made as the plugin's
// own background identity (tools/list and friends): kind plugin, no caller.
func backgroundContextClaims(pluginID string) pluginctx.Claims {
	return pluginctx.Claims{
		PluginID: pluginID,
		Kind:     plugincreds.KindPlugin,
		Sub:      "plugin:" + pluginID,
	}
}

// userContextSigning checks that the hub can sign a context token for the
// plugin's user caller and returns the per-request token supplier. It wraps
// pluginctx.ErrNoKey in errPluginContextKeyMissing so the routing paths can
// tell "no key" (a decision to make: 503 for opted-in plugins, warning-only
// before) from a signing failure.
func (s *Server) userContextSigning(ctx context.Context, r *http.Request, u *oidc.User, pluginID string, permissions []string) (pluginmcp.TokenFunc, error) {
	claims, err := s.pluginContextClaims(r, u, pluginID, permissions)
	if err != nil {
		return nil, err
	}
	if err := s.requireContextKey(ctx, pluginID, claims); err != nil {
		return nil, err
	}
	return s.pluginContextTokenFunc(pluginID, claims), nil
}

// requireContextKey reports whether the hub can sign a context token for the
// plugin stating the given claims. It wraps pluginctx.ErrNoKey in
// errPluginContextKeyMissing so a routing path can tell "no key" (a decision
// to make: 503 for opted-in plugins, warning-only before) from a signing
// failure. Routing paths that forward a caller the plugin verifies as the
// token alone must call this before forwarding.
func (s *Server) requireContextKey(ctx context.Context, pluginID string, claims pluginctx.Claims) error {
	if _, err := s.pluginContextToken(ctx, pluginID, claims); err != nil {
		if errors.Is(err, pluginctx.ErrNoKey) {
			return errPluginContextKeyMissing
		}
		return err
	}
	return nil
}

// pluginContextTokenFunc returns the per-HTTP-request token supplier the
// plugin MCP client stamps onto every request. It signs fresh each time —
// a token minted once per MCP session could expire mid-call — and answers
// "" when no key exists, which simply omits the header.
func (s *Server) pluginContextTokenFunc(pluginID string, claims pluginctx.Claims) pluginmcp.TokenFunc {
	return func(ctx context.Context) string {
		tok, err := s.pluginContextToken(ctx, pluginID, claims)
		if err != nil {
			if errors.Is(err, pluginctx.ErrNoKey) {
				slog.Warn("plugin context token: no signing key for plugin", "plugin", pluginID)
			} else {
				slog.Warn("plugin context token: signing failed", "plugin", pluginID, "error", err)
			}
			return ""
		}
		return tok
	}
}
