package controller

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgo "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	commonv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	"github.com/ainsel-project/ainsel/shared/api/plugin"
)

// The per-plugin caller-context key Secret: created once, rotated on request,
// rotated-out key dropped after the grace window — and never churned on a
// resync.

func keyTestPlugin() *commonv1alpha1.Plugin {
	p := &commonv1alpha1.Plugin{}
	p.APIVersion = "ainsel.dev/v1alpha1"
	p.Kind = "Plugin"
	p.Name = "mem0"
	p.Namespace = "plugins-ns"
	p.UID = "plugin-uid-1"
	return p
}

func keyTestReconciler(t *testing.T, objs ...clientgo.Object) (*PluginReconciler, *fake.ClientBuilder) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1: %v", err)
	}
	if err := commonv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add ainsel: %v", err)
	}
	b := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithStatusSubresource(&commonv1alpha1.Plugin{})
	r := &PluginReconciler{Client: b.Build(), Scheme: scheme}
	return r, b
}

func TestEnsurePluginKey_CreatesOnce(t *testing.T) {
	ctx := context.Background()
	p := keyTestPlugin()
	r, _ := keyTestReconciler(t, p)

	if err := r.ensurePluginKey(ctx, p); err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	key := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: plugin.KeySecretName(p.Name)}, key); err != nil {
		t.Fatalf("get key secret: %v", err)
	}

	if key.Labels[plugin.KeySecretLabel] != "true" || key.Labels[plugin.KeySecretLabelID] != p.Name {
		t.Fatalf("key labels = %v", key.Labels)
	}
	if len(key.OwnerReferences) != 1 || key.OwnerReferences[0].Kind != "Plugin" || key.OwnerReferences[0].UID != p.UID {
		t.Fatalf("owner references = %v", key.OwnerReferences)
	}
	current, ok := key.Data[plugin.KeySlotCurrent]
	if !ok || len(current) < plugin.MinKeyBytes {
		t.Fatalf("current slot = %q", current)
	}
	if _, err := hex.DecodeString(string(current)); err != nil {
		t.Fatalf("current is not hex: %v", err)
	}
	if _, ok := key.Data[plugin.KeySlotPrevious]; ok {
		t.Fatal("bootstrap key must not carry a previous slot")
	}

	// A resync must not touch the Secret: same content, same resourceVersion.
	rv := key.ResourceVersion
	if err := r.ensurePluginKey(ctx, p); err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	again := &corev1.Secret{}
	if err := r.Get(ctx, clientgo.ObjectKeyFromObject(key), again); err != nil {
		t.Fatalf("get key secret again: %v", err)
	}
	if again.ResourceVersion != rv {
		t.Fatalf("resync churned the key Secret: %s -> %s", rv, again.ResourceVersion)
	}
}

func TestEnsurePluginKey_RotatesOnRequest(t *testing.T) {
	ctx := context.Background()
	p := keyTestPlugin()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	r, _ := keyTestReconciler(t, p)
	r.Now = func() time.Time { return now }

	if err := r.ensurePluginKey(ctx, p); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	key := &corev1.Secret{}
	keyRef := types.NamespacedName{Namespace: p.Namespace, Name: plugin.KeySecretName(p.Name)}
	if err := r.Get(ctx, keyRef, key); err != nil {
		t.Fatalf("get: %v", err)
	}
	oldCurrent := string(key.Data[plugin.KeySlotCurrent])

	// An admin requests rotation.
	if key.Annotations == nil {
		key.Annotations = map[string]string{}
	}
	key.Annotations[plugin.KeyRotateAnnotation] = "true"
	if err := r.Update(ctx, key); err != nil {
		t.Fatalf("set rotate annotation: %v", err)
	}
	if err := r.ensurePluginKey(ctx, p); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	if err := r.Get(ctx, keyRef, key); err != nil {
		t.Fatalf("get after rotation: %v", err)
	}
	if string(key.Data[plugin.KeySlotPrevious]) != oldCurrent {
		t.Fatal("rotation did not keep the old current as previous")
	}
	if string(key.Data[plugin.KeySlotCurrent]) == oldCurrent {
		t.Fatal("rotation did not write a fresh current")
	}
	if key.Annotations[plugin.KeyRotateAnnotation] == "true" {
		t.Fatal("rotation did not drop the trigger annotation")
	}
	if got := key.Annotations[plugin.KeyRotatedAtAnnotation]; got != now.Format(time.RFC3339) {
		t.Fatalf("rotated-at = %q, want %q", got, now.Format(time.RFC3339))
	}
}

func TestEnsurePluginKey_DropsPreviousAfterGrace(t *testing.T) {
	ctx := context.Background()
	p := keyTestPlugin()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	r, _ := keyTestReconciler(t, p)
	r.Now = func() time.Time { return now }

	if err := r.ensurePluginKey(ctx, p); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	key := &corev1.Secret{}
	keyRef := types.NamespacedName{Namespace: p.Namespace, Name: plugin.KeySecretName(p.Name)}
	if err := r.Get(ctx, keyRef, key); err != nil {
		t.Fatalf("get: %v", err)
	}
	if key.Annotations == nil {
		key.Annotations = map[string]string{}
	}
	key.Annotations[plugin.KeyRotateAnnotation] = "true"
	if err := r.Update(ctx, key); err != nil {
		t.Fatalf("set rotate annotation: %v", err)
	}
	if err := r.ensurePluginKey(ctx, p); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	// Just inside the grace window: previous stays.
	now = now.Add(plugin.KeyRotationGrace - time.Minute)
	if err := r.ensurePluginKey(ctx, p); err != nil {
		t.Fatalf("ensure in grace: %v", err)
	}
	if err := r.Get(ctx, keyRef, key); err != nil {
		t.Fatalf("get in grace: %v", err)
	}
	if _, ok := key.Data[plugin.KeySlotPrevious]; !ok {
		t.Fatal("previous dropped inside the grace window")
	}

	// Past it: previous is dropped and the rotated-at stamp goes with it.
	now = now.Add(2 * time.Minute)
	if err := r.ensurePluginKey(ctx, p); err != nil {
		t.Fatalf("ensure after grace: %v", err)
	}
	if err := r.Get(ctx, keyRef, key); err != nil {
		t.Fatalf("get after grace: %v", err)
	}
	if _, ok := key.Data[plugin.KeySlotPrevious]; ok {
		t.Fatal("previous survived the grace window")
	}
	if _, ok := key.Annotations[plugin.KeyRotatedAtAnnotation]; ok {
		t.Fatal("rotated-at annotation survived the drop")
	}
}
