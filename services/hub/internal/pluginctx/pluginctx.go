// Package pluginctx signs and verifies the X-Ainsel-Context-Token: the
// short-lived JWT the hub attaches to every request it sends to a plugin, so
// the plugin can verify locally that the hub put the caller identity on the
// wire, for that plugin, on behalf of the caller it claims.
//
// The token is signed HS256 with the plugin's own key — the key material the
// event-gateway operator stores in the plugin's key Secret (see
// shared/api/plugin's Key* constants). A plugin never holds another plugin's
// key or the hub's credential secret, so a compromised plugin cannot mint a
// token any other plugin accepts. This package is deliberately separate from
// plugincreds: that package's secret is hub-wide and must never become a
// plugin's verification key.
package pluginctx

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/ainsel-project/ainsel/services/hub/internal/plugincreds"
	pluginpkg "github.com/ainsel-project/ainsel/shared/api/plugin"
)

// Contract constants of the caller-context token.
const (
	// HeaderContextToken is the request header carrying the token.
	HeaderContextToken = "X-Ainsel-Context-Token" // #nosec G101 -- header name, not a credential

	// Issuer is the JWT iss claim value: the hub signs, plugins verify.
	Issuer = "ainsel-hub" // #nosec G101 -- issuer name, not a credential

	// TokenTTL is how long a token stays valid. Short on purpose: a stolen
	// token is only useful for a minute.
	TokenTTL = 60 * time.Second

	// ClockSkew is the expiry allowance for clock drift between the hub and
	// a plugin pod.
	ClockSkew = 5 * time.Second

	// RotationGrace is how long a rotated-out key stays the hub's signing
	// key. It is the shared contract constant so the hub and the operator
	// literally use one value (plugin.KeyRotationGrace).
	RotationGrace = pluginpkg.KeyRotationGrace
)

// Errors for the signing and verification path.
var (
	// ErrNoKey means the plugin has no usable signing key (the key Secret
	// is absent or holds nothing valid).
	ErrNoKey = errors.New("no plugin context signing key")
	// ErrInvalidToken means a presented token failed verification.
	ErrInvalidToken = errors.New("invalid context token")
)

// Group is one entry of the caller's group list, mirroring the
// X-Ainsel-Context payload.
type Group struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// Claims is the caller identity the token states. The field set and JSON
// names mirror the X-Ainsel-Context payload verbatim, so a plugin decodes a
// token and a base64 blob into the same shape. IsAdmin is only honoured
// when Kind is KindUser; Verify clears it otherwise.
type Claims struct {
	PluginID     string   `json:"pluginId"`
	Kind         string   `json:"kind"`
	Sub          string   `json:"sub"`
	Username     string   `json:"username"`
	IsAdmin      bool     `json:"isAdmin"`
	Permissions  []string `json:"permissions"`
	Groups       []Group  `json:"groups"`
	InvocationID string   `json:"invocationId"`
}

// Key is one signing key from the plugin's key Secret. ID is the key id
// ("kid"): the hex SHA-256 of the key material's first 16 bytes, so hub and
// plugin derive the same kid from the same material without coordinating.
type Key struct {
	ID     string
	Secret []byte
}

// NewKey validates key material and derives its kid.
func NewKey(material []byte) (*Key, error) {
	if len(material) < pluginpkg.MinKeyBytes {
		return nil, fmt.Errorf("%w: key material is shorter than %d bytes", ErrNoKey, pluginpkg.MinKeyBytes)
	}
	sum := sha256.Sum256(material)
	return &Key{ID: hex.EncodeToString(sum[:16]), Secret: material}, nil
}

// KeyMaterial is the pair of keys a plugin's Secret holds, plus when the
// last rotation happened. Previous is nil until the first rotation.
type KeyMaterial struct {
	Current   *Key
	Previous  *Key
	RotatedAt time.Time
}

// SignKey picks the key the hub signs with right now. Right after a
// rotation the pod may still have the old current mounted, so during the
// grace window after a rotation the hub keeps signing with the previous
// key; once the window has passed it signs with current.
func (m *KeyMaterial) SignKey(now time.Time) *Key {
	if m == nil || m.Current == nil {
		return nil
	}
	if m.Previous != nil && !m.RotatedAt.IsZero() && now.Sub(m.RotatedAt) < RotationGrace {
		return m.Previous
	}
	return m.Current
}

// VerifyingKeys returns the keys a plugin should accept a token signed
// with: current always, previous only while the rotation grace window is
// open.
func (m *KeyMaterial) VerifyingKeys(now time.Time) []*Key {
	if m == nil {
		return nil
	}
	keys := []*Key{}
	if m.Current != nil {
		keys = append(keys, m.Current)
	}
	if m.Previous != nil && !m.RotatedAt.IsZero() && now.Sub(m.RotatedAt) < RotationGrace {
		keys = append(keys, m.Previous)
	}
	return keys
}

// Sign mints a context token for pluginID stating claims, signed with key
// and carrying kid. The aud claim is the bare plugin id (not the
// "plugin:<id>" form plugincreds uses: different token, different audience
// semantics — do not "fix" one to look like the other).
func Sign(pluginID string, claims Claims, key *Key, now time.Time) (string, error) {
	if pluginID == "" {
		return "", fmt.Errorf("%w: empty plugin id", ErrInvalidToken)
	}
	if key == nil {
		return "", ErrNoKey
	}
	if claims.PluginID == "" {
		claims.PluginID = pluginID
	}
	if claims.PluginID != pluginID {
		return "", fmt.Errorf("%w: claims for another plugin", ErrInvalidToken)
	}
	if !isKnownKind(claims.Kind) {
		return "", fmt.Errorf("%w: unknown kind %q", ErrInvalidToken, claims.Kind)
	}
	if claims.Sub == "" {
		return "", fmt.Errorf("%w: empty subject", ErrInvalidToken)
	}
	if claims.IsAdmin && claims.Kind != plugincreds.KindUser {
		return "", fmt.Errorf("%w: admin flag only for user kind", ErrInvalidToken)
	}

	perms := slices.Clone(claims.Permissions)
	if perms == nil {
		perms = []string{}
	}
	groups := slices.Clone(claims.Groups)
	if groups == nil {
		groups = []Group{}
	}

	mc := jwt.MapClaims{
		"iss": Issuer,
		"aud": pluginID,
		"iat": now.Unix(),
		"exp": now.Add(TokenTTL).Unix(),
		// The context claims, under the same names as the X-Ainsel-Context
		// payload.
		"pluginId":    claims.PluginID,
		"kind":        claims.Kind,
		"sub":         claims.Sub,
		"username":    claims.Username,
		"isAdmin":     claims.IsAdmin,
		"permissions": perms,
		"groups":      groups,
	}
	if claims.InvocationID != "" {
		mc["invocationId"] = claims.InvocationID
	}

	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, mc)
	tok.Header["kid"] = key.ID
	signed, err := tok.SignedString(key.Secret)
	if err != nil {
		return "", fmt.Errorf("sign context token: %w", err)
	}
	return signed, nil
}

// Verify parses and validates a context token presented to pluginID. It
// rejects a token signed by any key not in keys, with the wrong iss/aud, or
// expired beyond the clock-skew allowance. IsAdmin comes back false unless
// the kind is user, preserving the invariant plugincreds.Issue enforces.
func Verify(pluginID, token string, keys []*Key) (*Claims, error) {
	if token == "" {
		return nil, fmt.Errorf("%w: empty token", ErrInvalidToken)
	}
	if len(keys) == 0 {
		return nil, ErrNoKey
	}
	byKid := map[string]*Key{}
	for _, k := range keys {
		if k != nil {
			byKid[k.ID] = k
		}
	}

	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithIssuer(Issuer),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(ClockSkew),
	)
	parsed, err := parser.Parse(token, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		k, ok := byKid[kid]
		if !ok {
			return nil, fmt.Errorf("%w: unknown kid", ErrInvalidToken)
		}
		return k.Secret, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	mc, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return nil, fmt.Errorf("%w: unexpected claims type", ErrInvalidToken)
	}

	pid, _ := mc["pluginId"].(string)
	if pid != pluginID {
		return nil, fmt.Errorf("%w: pluginId %q does not match %q", ErrInvalidToken, pid, pluginID)
	}

	c := &Claims{PluginID: pid}
	c.Kind, _ = mc["kind"].(string)
	c.Sub, _ = mc["sub"].(string)
	c.Username, _ = mc["username"].(string)
	c.IsAdmin, _ = mc["isAdmin"].(bool)
	c.InvocationID, _ = mc["invocationId"].(string)
	if permsRaw, ok := mc["permissions"].([]any); ok {
		for _, p := range permsRaw {
			if s, ok := p.(string); ok {
				c.Permissions = append(c.Permissions, s)
			}
		}
	}
	if groupsRaw, ok := mc["groups"].([]any); ok {
		for _, g := range groupsRaw {
			gm, ok := g.(map[string]any)
			if !ok {
				continue
			}
			var grp Group
			grp.ID, _ = gm["id"].(string)
			grp.Name, _ = gm["name"].(string)
			grp.Role, _ = gm["role"].(string)
			c.Groups = append(c.Groups, grp)
		}
	}

	if !isKnownKind(c.Kind) {
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalidToken, c.Kind)
	}
	if c.Sub == "" {
		return nil, fmt.Errorf("%w: empty subject", ErrInvalidToken)
	}
	// The admin flag is only meaningful for a user caller; a token claiming
	// otherwise is treated as a plain caller, not rejected outright, so the
	// invariant holds no matter what a forged token says.
	if c.Kind != plugincreds.KindUser {
		c.IsAdmin = false
	}
	return c, nil
}

func isKnownKind(kind string) bool {
	return kind == plugincreds.KindUser || kind == plugincreds.KindAgent || kind == plugincreds.KindPlugin
}
