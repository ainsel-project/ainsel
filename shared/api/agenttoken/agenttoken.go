// Package agenttoken is the contract for an agent's own hub credential: one
// token per Agent, minted by the agent-operator, stored in a Secret the Agent
// owns, handed to the agent's containers as an env var, and verified by the
// hub. It is the shared vocabulary of the two sides, so they cannot drift.
//
// Why a per-agent token: the shared HUB_INTERNAL_VALIDATE_SECRET proves only
// "something inside the platform", and the agent's name travels next to it as
// a plain claim (the {name} path segment, the X-Ainsel-Agent header, the
// agentName field of a log line). Any holder of the shared secret could claim
// any agent. An agent token names its agent, so the hub reads the caller from
// the credential rather than from the request (issue #458).
//
// Format: "agt.<agent>.<secret>", where <agent> is the Agent resource name and
// <secret> is 32 random bytes, base64url without padding. The agent name is in
// the clear on purpose: it tells the verifier which Secret to compare against
// without a lookup table. It is not trusted on its own — the whole token must
// equal the value stored in that agent's Secret.
package agenttoken

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
)

const (
	// EnvName is the env var the operator sets on an agent's runtime
	// container and its MCP sidecars, from the agent's token Secret.
	EnvName = "AINSEL_AGENT_TOKEN" // #nosec G101 -- an env var name, not a credential

	// Header carries the token on the hub's internal REST routes (task
	// fetch/ack/nack, task logs, task messages, the chat sidecar routes).
	// The MCP endpoints take it as "Authorization: Bearer <token>" instead,
	// because MCP clients only send a bearer.
	Header = "X-Agent-Token"

	// SecretKey is the data key holding the token in the agent's Secret.
	SecretKey = "token"

	// AgentLabel marks a token Secret and names the Agent it belongs to. The
	// hub refuses a Secret without it, so a Secret that merely happens to
	// have the right name is not a credential.
	AgentLabel = "ainsel.dev/agent-hub-token"

	prefix      = "agt."
	secretBytes = 32
)

// agentName matches an Agent resource name (a DNS-1123 label).
var agentName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// SecretName is the name of the Secret holding the token of the Agent
// resource named agent. It follows the operator's "agent-<name>-…" naming of
// the objects it owns for an agent.
func SecretName(agent string) string {
	return "agent-" + agent + "-hub-token"
}

// New mints a fresh token for the Agent resource named agent.
func New(agent string) (string, error) {
	if !agentName.MatchString(agent) {
		return "", fmt.Errorf("agent token: invalid agent name %q", agent)
	}
	b := make([]byte, secretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("agent token: %w", err)
	}
	return prefix + agent + "." + base64.RawURLEncoding.EncodeToString(b), nil
}

// Agent returns the agent a token claims to belong to, and false when the
// value does not have the shape of an agent token at all. A true result says
// nothing about validity: only a comparison with the stored Secret does.
func Agent(token string) (string, bool) {
	rest, ok := strings.CutPrefix(token, prefix)
	if !ok {
		return "", false
	}
	agent, secret, ok := strings.Cut(rest, ".")
	if !ok || !agentName.MatchString(agent) {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(raw) != secretBytes {
		return "", false
	}
	return agent, true
}

// Valid reports whether token is a well-formed token for agent. The operator
// uses it to keep an existing Secret and to replace a malformed one.
func Valid(token, agent string) bool {
	got, ok := Agent(token)
	return ok && got == agent
}
