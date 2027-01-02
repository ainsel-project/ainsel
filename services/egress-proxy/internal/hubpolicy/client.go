// Package hubpolicy reads an agent's effective egress policy from the hub,
// authenticated with the agent's own token, and caches the answer briefly.
package hubpolicy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
	"github.com/ainsel-project/ainsel/shared/api/egress"
)

// ErrUnauthorized means the credential is not a valid agent token.
var ErrUnauthorized = errors.New("not a valid agent token")

// Client answers "what may the agent holding this token reach".
type Client struct {
	hubURL string
	http   *http.Client
	ttl    time.Duration
	now    func() time.Time

	mu    sync.Mutex
	cache map[[32]byte]entry
}

type entry struct {
	policy  egress.AgentPolicy
	err     error
	expires time.Time
}

// rejectTTL is how long a token the hub refused stays refused without asking
// again: long enough that a misconfigured client retrying in a loop does not
// hammer the hub, short enough that a freshly minted token works at once.
const rejectTTL = 5 * time.Second

// maxEntries bounds the cache; past it, expired entries are dropped.
const maxEntries = 4096

// New returns a client for the hub at hubURL that caches each answer for ttl.
// A policy change on the hub reaches a running task within ttl.
func New(hubURL string, httpClient *http.Client, ttl time.Duration) *Client {
	return &Client{
		hubURL: strings.TrimSuffix(hubURL, "/"),
		http:   httpClient,
		ttl:    ttl,
		now:    time.Now,
		cache:  map[[32]byte]entry{},
	}
}

// Policy returns the effective policy of the agent the token belongs to. It
// returns ErrUnauthorized for a token the hub does not accept, and another
// error when the hub cannot answer — the caller must then deny (fail closed).
func (c *Client) Policy(ctx context.Context, token string) (egress.AgentPolicy, error) {
	agent, ok := agenttoken.Agent(token)
	if !ok {
		return egress.AgentPolicy{}, ErrUnauthorized
	}
	key := sha256.Sum256([]byte(token))
	now := c.now()

	c.mu.Lock()
	if e, ok := c.cache[key]; ok && now.Before(e.expires) {
		c.mu.Unlock()
		return e.policy, e.err
	}
	c.mu.Unlock()

	policy, err := c.fetch(ctx, agent, token)
	switch {
	case err == nil:
		c.store(key, entry{policy: policy, expires: now.Add(c.ttl)})
	case errors.Is(err, ErrUnauthorized):
		c.store(key, entry{err: err, expires: now.Add(rejectTTL)})
	}
	return policy, err
}

func (c *Client) store(key [32]byte, e entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= maxEntries {
		now := c.now()
		for k, old := range c.cache {
			if !now.Before(old.expires) {
				delete(c.cache, k)
			}
		}
	}
	c.cache[key] = e
}

func (c *Client) fetch(ctx context.Context, agent, token string) (egress.AgentPolicy, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.hubURL+egress.InternalPath(agent), nil)
	if err != nil {
		return egress.AgentPolicy{}, err
	}
	req.Header.Set(agenttoken.Header, token)
	resp, err := c.http.Do(req)
	if err != nil {
		return egress.AgentPolicy{}, fmt.Errorf("ask hub: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return egress.AgentPolicy{}, ErrUnauthorized
	default:
		return egress.AgentPolicy{}, fmt.Errorf("ask hub: status %d", resp.StatusCode)
	}
	var policy egress.AgentPolicy
	if err := json.NewDecoder(resp.Body).Decode(&policy); err != nil {
		return egress.AgentPolicy{}, fmt.Errorf("ask hub: decode: %w", err)
	}
	if policy.Agent != agent {
		return egress.AgentPolicy{}, fmt.Errorf("ask hub: answer is for agent %q, not %q", policy.Agent, agent)
	}
	return policy, nil
}
