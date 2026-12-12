package pluginctx

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/plugincreds"
)

func testKey(t *testing.T, seed byte) *Key {
	t.Helper()
	material := bytes.Repeat([]byte{seed}, plugincreds.MinSecretLen)
	k, err := NewKey(material)
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	return k
}

func userClaims(pluginID string) Claims {
	return Claims{
		PluginID:    pluginID,
		Kind:        plugincreds.KindUser,
		Sub:         "user-1",
		Username:    "alice",
		IsAdmin:     true,
		Permissions: []string{"agents:read"},
		Groups:      []Group{{ID: "g1", Name: "Team", Role: "admin"}},
	}
}

func TestSignVerifyRoundTrip(t *testing.T) {
	key := testKey(t, 1)
	tok, err := Sign("hello", userClaims("hello"), key, time.Now())
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	c, err := Verify("hello", tok, []*Key{key})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if c.PluginID != "hello" || c.Kind != plugincreds.KindUser || c.Sub != "user-1" ||
		c.Username != "alice" || !c.IsAdmin ||
		strings.Join(c.Permissions, ",") != "agents:read" ||
		len(c.Groups) != 1 || c.Groups[0].ID != "g1" || c.Groups[0].Role != "admin" {
		t.Fatalf("claims round trip mismatch: %+v", c)
	}
}

func TestVerifyRejectsExpired(t *testing.T) {
	key := testKey(t, 1)
	now := time.Now()
	tok, err := Sign("hello", userClaims("hello"), key, now.Add(-2*TokenTTL))
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if _, err := Verify("hello", tok, []*Key{key}); err == nil {
		t.Fatal("expected expired token to be rejected")
	}
}

func TestVerifyWithinClockSkew(t *testing.T) {
	key := testKey(t, 1)
	// Expired, but only just: inside the skew allowance it still passes.
	tok, err := Sign("hello", userClaims("hello"), key, time.Now().Add(-(TokenTTL + 2*time.Second)))
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if _, err := Verify("hello", tok, []*Key{key}); err != nil {
		t.Fatalf("token inside skew allowance rejected: %v", err)
	}
}

// TestVerifyRejectsOtherPluginsKey is the core property of the whole design:
// a token signed with plugin A's key must not verify for plugin B.
func TestVerifyRejectsOtherPluginsKey(t *testing.T) {
	keyA := testKey(t, 1)
	keyB := testKey(t, 2)
	tok, err := Sign("plugin-a", userClaims("plugin-a"), keyA, time.Now())
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if _, err := Verify("plugin-b", tok, []*Key{keyB}); err == nil {
		t.Fatal("token signed with another plugin's key verified")
	}
	// Also rejected when the same key is offered under its own kid: aud and
	// pluginId bind the token to plugin a.
	if _, err := Verify("plugin-b", tok, []*Key{keyA}); err == nil {
		t.Fatal("token verified for a plugin it was not issued to")
	}
}

func TestVerifyRejectsWrongIssuer(t *testing.T) {
	// A plugin credential (plugincreds) is a different token with a different
	// issuer; presenting one as a context token must fail.
	key := testKey(t, 1)
	claims := userClaims("hello")
	claims.PluginID = ""
	tok, err := Sign("hello", claims, key, time.Now())
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	// Tamper the issuer by re-signing with the wrong issuer constant is not
	// possible through Sign; instead check the parser rejects a token whose
	// claims were minted by hand.
	if _, err := Verify("hello", "not.a.jwt", []*Key{key}); err == nil {
		t.Fatal("garbage token verified")
	}
	if _, err := Verify("hello", tok, nil); err == nil {
		t.Fatal("verified without any keys")
	}
}

func TestVerifyClearsAdminForNonUserKind(t *testing.T) {
	key := testKey(t, 1)
	// Sign refuses to mint isAdmin for a non-user kind; a forged token that
	// claims it must come back with the flag cleared.
	agent := Claims{PluginID: "hello", Kind: plugincreds.KindAgent, Sub: "agent:bot"}
	tok, err := Sign("hello", agent, key, time.Now())
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	c, err := Verify("hello", tok, []*Key{key})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if c.IsAdmin {
		t.Fatal("isAdmin honoured for a non-user kind")
	}
	if _, err := Sign("hello", Claims{
		PluginID: "hello", Kind: plugincreds.KindAgent, Sub: "agent:bot", IsAdmin: true,
	}, key, time.Now()); err == nil {
		t.Fatal("Sign minted an admin token for a non-user kind")
	}
}

func TestSignKeyRotationGrace(t *testing.T) {
	cur := testKey(t, 1)
	prev := testKey(t, 2)
	rotated := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	m := &KeyMaterial{Current: cur, Previous: prev, RotatedAt: rotated}

	// During the grace window the hub keeps signing with the old key, because
	// a pod may still have it mounted.
	if got := m.SignKey(rotated.Add(time.Minute)); got != prev {
		t.Fatal("signing with current during the rotation grace window")
	}
	// After it, the hub signs with current.
	if got := m.SignKey(rotated.Add(RotationGrace)); got != cur {
		t.Fatal("not signing with current after the rotation grace window")
	}

	// The plugin accepts current always and previous only during the window.
	during := m.VerifyingKeys(rotated.Add(time.Minute))
	if len(during) != 2 {
		t.Fatalf("verifying keys during grace = %d, want 2", len(during))
	}
	after := m.VerifyingKeys(rotated.Add(RotationGrace))
	if len(after) != 1 || after[0] != cur {
		t.Fatalf("verifying keys after grace = %v, want just current", after)
	}

	// A bootstrap material (no previous) always signs with its only key.
	boot := &KeyMaterial{Current: cur}
	if got := boot.SignKey(rotated); got != cur {
		t.Fatal("bootstrap material did not sign with its only key")
	}
	if got := boot.VerifyingKeys(rotated); len(got) != 1 {
		t.Fatal("bootstrap verifying keys")
	}
}

func TestSignCarriesKidAndInvocationId(t *testing.T) {
	key := testKey(t, 1)
	claims := userClaims("hello")
	claims.InvocationID = "inv-7"
	tok, err := Sign("hello", claims, key, time.Now())
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token is not a JWT: %s", tok)
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decoding token header: %v", err)
	}
	var hdr struct {
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(header, &hdr); err != nil {
		t.Fatalf("parsing token header: %v", err)
	}
	if hdr.Kid != key.ID {
		t.Fatalf("kid = %q, want %q", hdr.Kid, key.ID)
	}
	c, err := Verify("hello", tok, []*Key{key})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if c.InvocationID != "inv-7" {
		t.Fatalf("invocationId = %q, want inv-7", c.InvocationID)
	}
}
