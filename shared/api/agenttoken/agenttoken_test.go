package agenttoken

import (
	"strings"
	"testing"
)

func TestNewRoundTrips(t *testing.T) {
	tok, err := New("a-1b2c3d4e")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "agt.a-1b2c3d4e.") {
		t.Fatalf("token %q lacks the agent prefix", tok)
	}
	agent, ok := Agent(tok)
	if !ok || agent != "a-1b2c3d4e" {
		t.Fatalf("Agent(%q) = %q, %v", tok, agent, ok)
	}
	if !Valid(tok, "a-1b2c3d4e") {
		t.Fatal("a fresh token is not valid for its own agent")
	}
	if Valid(tok, "a-other") {
		t.Fatal("a token is valid for another agent")
	}
}

func TestNewIsRandom(t *testing.T) {
	a, _ := New("a-x")
	b, _ := New("a-x")
	if a == b {
		t.Fatal("two tokens for one agent are equal")
	}
}

func TestNewRejectsInvalidName(t *testing.T) {
	for _, name := range []string{"", "A-upper", "has.dot", "-lead", strings.Repeat("a", 64)} {
		if _, err := New(name); err == nil {
			t.Errorf("New(%q) accepted an invalid agent name", name)
		}
	}
}

func TestAgentRejectsMalformed(t *testing.T) {
	good, _ := New("a-x")
	secret := good[strings.LastIndex(good, ".")+1:]
	for _, tok := range []string{
		"",
		"the-shared-internal-secret",
		"agt.",
		"agt.a-x",
		"agt.a-x.",
		"agt.a-x.not*base64",
		"agt.a-x." + secret[:10],
		"agt.A-X." + secret,
		"agt.a-x." + secret + "AA",
		"xgt.a-x." + secret,
	} {
		if agent, ok := Agent(tok); ok {
			t.Errorf("Agent(%q) = %q, want not a token", tok, agent)
		}
	}
}

func TestSecretName(t *testing.T) {
	if got := SecretName("a-1"); got != "agent-a-1-hub-token" {
		t.Fatalf("SecretName = %q", got)
	}
}
