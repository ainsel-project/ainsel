package pluginctx

import (
	"context"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ainsel-project/ainsel/shared/api/plugin"
)

// defaultKeyCacheTTL is how long a plugin's key material stays cached before
// the loader re-reads the Secret. A rotation the operator performs shows up
// in the hub within one cache window, and the rotation grace window is far
// longer than that, so the switch-over stays safe.
const defaultKeyCacheTTL = 30 * time.Second

// keyCacheEntry is one cached read of a plugin's key Secret.
type keyCacheEntry struct {
	keys    *KeyMaterial
	fetched time.Time
}

// Loader reads the per-plugin caller-context signing keys. It fetches each
// plugin's key Secret by its deterministic name (a get, never a list: the
// hub needs one plugin's key, not every Secret in the namespace) and caches
// the material briefly.
type Loader struct {
	client   client.Client
	ns       string
	cacheTTL time.Duration

	mu    sync.Mutex
	cache map[string]keyCacheEntry

	// now is the clock used for cache expiry and rotation grace checks;
	// tests override it.
	now func() time.Time
}

// NewLoader returns a Loader reading key Secrets in ns. client may be nil,
// in which case every lookup reports ErrNoKey: a hub without a Kubernetes
// client simply has no keys to sign with.
func NewLoader(c client.Client, ns string) *Loader {
	return &Loader{
		client:   c,
		ns:       ns,
		cacheTTL: defaultKeyCacheTTL,
		cache:    make(map[string]keyCacheEntry),
		now:      time.Now,
	}
}

// Keys returns the plugin's key material, cached. It reports ErrNoKey when
// the Secret is absent or holds no usable current key.
func (l *Loader) Keys(ctx context.Context, pluginID string) (*KeyMaterial, error) {
	l.mu.Lock()
	entry, ok := l.cache[pluginID]
	l.mu.Unlock()
	if ok && l.now().Sub(entry.fetched) < l.cacheTTL {
		return entry.keys, nil
	}

	keys, err := l.fetch(ctx, pluginID)
	if err != nil {
		// A failed read is not cached: the next request tries again.
		return nil, err
	}

	l.mu.Lock()
	l.cache[pluginID] = keyCacheEntry{keys: keys, fetched: l.now()}
	l.mu.Unlock()
	return keys, nil
}

// Invalidate drops a plugin's cached keys, forcing the next read to the API.
func (l *Loader) Invalidate(pluginID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.cache, pluginID)
}

func (l *Loader) fetch(ctx context.Context, pluginID string) (*KeyMaterial, error) {
	if l.client == nil {
		return nil, fmt.Errorf("%w: no kubernetes client", ErrNoKey)
	}
	secret := &corev1.Secret{}
	if err := l.client.Get(ctx, client.ObjectKey{
		Namespace: l.ns,
		Name:      plugin.KeySecretName(pluginID),
	}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: plugin %s", ErrNoKey, pluginID)
		}
		return nil, fmt.Errorf("getting key secret for plugin %s: %w", pluginID, err)
	}
	return ParseKeyMaterial(secret)
}

// ParseKeyMaterial reads current and previous key slots from a key Secret.
// Current must hold at least MinKeyBytes of material; previous is optional
// and, when present but too short, is ignored rather than fatal (a bad
// previous must not take a working plugin down).
func ParseKeyMaterial(secret *corev1.Secret) (*KeyMaterial, error) {
	currentRaw, ok := secret.Data[plugin.KeySlotCurrent]
	if !ok || len(currentRaw) == 0 {
		return nil, fmt.Errorf("%w: secret %s has no %s slot", ErrNoKey, secret.Name, plugin.KeySlotCurrent)
	}
	current, err := NewKey(currentRaw)
	if err != nil {
		return nil, err
	}
	m := &KeyMaterial{Current: current}
	if prevRaw, ok := secret.Data[plugin.KeySlotPrevious]; ok && len(prevRaw) > 0 {
		if prev, err := NewKey(prevRaw); err == nil {
			m.Previous = prev
		}
	}
	if ts, ok := secret.Annotations[plugin.KeyRotatedAtAnnotation]; ok {
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			m.RotatedAt = t.UTC()
		}
	}
	return m, nil
}
