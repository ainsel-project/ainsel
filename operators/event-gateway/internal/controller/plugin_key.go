package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	commonv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	"github.com/ainsel-project/ainsel/shared/api/plugin"
)

// The per-plugin caller-context signing key. The hub signs
// X-Ainsel-Context-Token with the key in this Secret and the plugin verifies
// it (pluginctx on the hub side; shared/api/plugin holds the names).
//
// The operator never renders the plugin's Deployment — the plugin's own chart
// declares an optional volume mounting this Secret (docs/writing-a-plugin.md).
// The operator's job is only the key's lifecycle: create it once, rotate it on
// request, drop the rotated-out key after the grace window.

// keyMaterialBytes is how much randomness each generated key holds. The
// Secret stores the material hex-encoded so the mounted file is ASCII.
const keyMaterialBytes = 32

// ensurePluginKey reconciles the plugin's caller-context signing key Secret:
// it creates the key once, and otherwise applies at most one rotation step.
//
//   - absent            → create with a fresh current key
//   - rotate requested  → move current to previous, write a fresh current,
//     stamp rotated-at, drop the request
//   - rotated-out key past the grace window → drop previous
//
// Every step is idempotent: a resync of a healthy plugin writes nothing.
func (r *PluginReconciler) ensurePluginKey(ctx context.Context, p *commonv1alpha1.Plugin) error {
	key := &corev1.Secret{}
	keyRef := types.NamespacedName{Namespace: p.Namespace, Name: plugin.KeySecretName(p.Name)}
	err := r.Get(ctx, keyRef, key)
	if apierrors.IsNotFound(err) {
		return r.createPluginKey(ctx, p)
	}
	if err != nil {
		return fmt.Errorf("getting key secret %s: %w", keyRef, err)
	}

	// Rotation request: an admin (or a future maintenance job) sets
	// ainsel.io/rotate-key=true on the Secret.
	if key.Annotations[plugin.KeyRotateAnnotation] == "true" {
		return r.rotatePluginKey(ctx, p, key)
	}

	// Grace window over: the rotated-out key has had at least the token TTL
	// plus the pod-reload slack, and the hub has stopped signing with it.
	if _, hasPrev := key.Data[plugin.KeySlotPrevious]; hasPrev {
		if rotatedAt, err := time.Parse(time.RFC3339, key.Annotations[plugin.KeyRotatedAtAnnotation]); err == nil &&
			r.now().After(rotatedAt.Add(graceWindow)) {
			patch := client.MergeFrom(key.DeepCopy())
			delete(key.Data, plugin.KeySlotPrevious)
			delete(key.Annotations, plugin.KeyRotatedAtAnnotation)
			if err := r.Patch(ctx, key, patch); err != nil {
				return fmt.Errorf("dropping rotated-out key %s: %w", keyRef, err)
			}
		}
	}
	return nil
}

// graceWindow is how long a rotated-out key stays in the Secret and in the
// hub's signing rotation. It must match the hub's pluginctx.RotationGrace:
// the hub keeps signing with the previous key for exactly this long after a
// rotation, so dropping it any sooner would 401 every request during the
// pod-reload window.
const graceWindow = 10 * time.Minute

func (r *PluginReconciler) createPluginKey(ctx context.Context, p *commonv1alpha1.Plugin) error {
	material, err := newKeyMaterial()
	if err != nil {
		return fmt.Errorf("generating key for plugin %s: %w", p.Name, err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      plugin.KeySecretName(p.Name),
			Namespace: p.Namespace,
			Labels: map[string]string{
				plugin.KeySecretLabel:   "true",
				plugin.KeySecretLabelID: p.Name,
			},
			OwnerReferences: []metav1.OwnerReference{
				// Deleting the Plugin deletes its key. The Plugin CR is
				// registered by the plugin's own chart; the key belongs to
				// it, so its deletion cascades.
				{
					APIVersion: commonv1alpha1.GroupVersion.String(),
					Kind:       "Plugin",
					Name:       p.Name,
					UID:        p.UID,
				},
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			plugin.KeySlotCurrent: []byte(material),
		},
	}
	if err := r.Create(ctx, secret); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating key secret for plugin %s: %w", p.Name, err)
	}
	return nil
}

func (r *PluginReconciler) rotatePluginKey(ctx context.Context, p *commonv1alpha1.Plugin, key *corev1.Secret) error {
	current, ok := key.Data[plugin.KeySlotCurrent]
	if !ok || len(current) < plugin.MinKeyBytes {
		// Nothing usable to rotate from: treat it as a fresh bootstrap.
		return r.recreatePluginKey(ctx, p, key)
	}
	material, err := newKeyMaterial()
	if err != nil {
		return fmt.Errorf("rotating key for plugin %s: %w", p.Name, err)
	}

	patch := client.MergeFrom(key.DeepCopy())
	key.Data[plugin.KeySlotPrevious] = current
	key.Data[plugin.KeySlotCurrent] = []byte(material)
	if key.Annotations == nil {
		key.Annotations = map[string]string{}
	}
	key.Annotations[plugin.KeyRotatedAtAnnotation] = r.now().UTC().Format(time.RFC3339)
	delete(key.Annotations, plugin.KeyRotateAnnotation)
	if err := r.Patch(ctx, key, patch); err != nil {
		return fmt.Errorf("rotating key secret for plugin %s: %w", p.Name, err)
	}
	logf.FromContext(ctx).Info("rotated plugin context signing key", "plugin", p.Name)
	return nil
}

func (r *PluginReconciler) recreatePluginKey(ctx context.Context, p *commonv1alpha1.Plugin, key *corev1.Secret) error {
	material, err := newKeyMaterial()
	if err != nil {
		return fmt.Errorf("recreating key for plugin %s: %w", p.Name, err)
	}
	patch := client.MergeFrom(key.DeepCopy())
	key.Data = map[string][]byte{plugin.KeySlotCurrent: []byte(material)}
	key.Annotations = map[string]string{}
	if err := r.Patch(ctx, key, patch); err != nil {
		return fmt.Errorf("recreating key secret for plugin %s: %w", p.Name, err)
	}
	return nil
}

// newKeyMaterial returns MinKeyBytes bytes of randomness, hex-encoded so the
// mounted file is plain ASCII. Key bytes are never logged.
func newKeyMaterial() (string, error) {
	buf := make([]byte, keyMaterialBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
