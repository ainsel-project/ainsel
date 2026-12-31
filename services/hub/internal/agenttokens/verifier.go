// Package agenttokens verifies an agent's own hub credential (issue #458).
//
// The agent-operator mints one token per Agent and keeps it in an Agent-owned
// Secret (see shared/api/agenttoken). A caller that presents such a token is
// that agent: the hub takes the agent's name from the verified credential, not
// from the request path, a header, or a body field the caller filled in.
package agenttokens

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
)

// ErrInvalid means the value is not a valid agent token: malformed, for an
// agent without a token Secret, or not equal to the stored token. Callers
// answer 401. Any other error is the hub failing to check (503).
var ErrInvalid = errors.New("invalid agent token")

// DefaultTTL bounds how long a verified token is trusted without reading its
// Secret again. It is also how long a rotated-away token keeps working: the
// window an operator accepts when rotating by deleting the Secret.
const DefaultTTL = 30 * time.Second

// Verifier checks agent tokens against the agent token Secrets in one
// namespace. Safe for concurrent use.
type Verifier struct {
	reader client.Reader
	ns     string
	ttl    time.Duration
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]entry // agent name → last verified token
}

type entry struct {
	sum   [sha256.Size]byte
	until time.Time
}

// New returns a Verifier reading Secrets in namespace ns.
func New(reader client.Reader, ns string) *Verifier {
	return &Verifier{reader: reader, ns: ns, ttl: DefaultTTL, now: time.Now, cache: map[string]entry{}}
}

// Verify returns the agent a token belongs to. It returns ErrInvalid for a
// token that does not check out, and another error when the Secret could not
// be read.
func (v *Verifier) Verify(ctx context.Context, token string) (string, error) {
	agent, ok := agenttoken.Agent(token)
	if !ok {
		return "", ErrInvalid
	}
	sum := sha256.Sum256([]byte(token))
	now := v.now()

	v.mu.Lock()
	cached, hit := v.cache[agent]
	v.mu.Unlock()
	if hit && now.Before(cached.until) && subtle.ConstantTimeCompare(cached.sum[:], sum[:]) == 1 {
		return agent, nil
	}

	secret := &corev1.Secret{}
	err := v.reader.Get(ctx, types.NamespacedName{Name: agenttoken.SecretName(agent), Namespace: v.ns}, secret)
	if apierrors.IsNotFound(err) {
		v.forget(agent)
		return "", ErrInvalid
	}
	if err != nil {
		return "", fmt.Errorf("reading agent token secret: %w", err)
	}
	// The label is the operator's mark that this Secret is the token of this
	// agent. A Secret that merely has the right name is not a credential.
	if secret.Labels[agenttoken.AgentLabel] != agent {
		v.forget(agent)
		return "", ErrInvalid
	}
	stored := sha256.Sum256(secret.Data[agenttoken.SecretKey])
	if subtle.ConstantTimeCompare(stored[:], sum[:]) != 1 {
		// A wrong token for an agent says nothing about its right token, but
		// a cached entry for an older token must not outlive a rotation.
		if hit && subtle.ConstantTimeCompare(cached.sum[:], stored[:]) != 1 {
			v.forget(agent)
		}
		return "", ErrInvalid
	}

	v.mu.Lock()
	v.cache[agent] = entry{sum: sum, until: now.Add(v.ttl)}
	v.mu.Unlock()
	return agent, nil
}

func (v *Verifier) forget(agent string) {
	v.mu.Lock()
	delete(v.cache, agent)
	v.mu.Unlock()
}
