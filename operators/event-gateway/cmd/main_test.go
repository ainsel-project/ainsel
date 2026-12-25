package main

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestEnvList(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  []string
	}{
		{name: "unset or empty", value: "", want: nil},
		{name: "single", value: "ghcr-pull", want: []string{"ghcr-pull"}},
		{name: "multiple trimmed", value: " ghcr-pull , regcred ,, other ", want: []string{"ghcr-pull", "regcred", "other"}},
		{name: "only separators", value: " , , ", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := envList(tt.value)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("envList() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRegistryKeychainFromClient(t *testing.T) {
	ctx := context.Background()
	secret := dockerSecret("regcred", "registry.example.com", "old-user", "old-pass")
	client := fake.NewSimpleClientset(secret)

	kc, err := registryKeychainFromClient(ctx, client, "lint", []string{"regcred"})
	if err != nil {
		t.Fatalf("registryKeychainFromClient: %v", err)
	}
	assertRegistryCredentials(t, kc, "registry.example.com", "old-user", "old-pass")

	// The named Secret is read in the configured namespace. There must be no
	// ServiceAccount lookup or other implicit credential source.
	actions := client.Actions()
	if len(actions) != 1 {
		t.Fatalf("client actions = %d, want one Secret read: %v", len(actions), actions)
	}
	get, ok := actions[0].(k8stesting.GetAction)
	if !ok {
		t.Fatalf("client action has type %T, want GetAction", actions[0])
	}
	if get.GetNamespace() != "lint" || get.GetName() != "regcred" || get.GetResource().Resource != "secrets" {
		t.Errorf("client action = %s %s/%s, want get secret lint/regcred", get.GetVerb(), get.GetNamespace(), get.GetName())
	}

	// The keychain parses Secret data at construction. Rotating the Secret does
	// not mutate an existing keychain; restart is required to pick it up.
	rotated := dockerSecret("regcred", "registry.example.com", "new-user", "new-pass")
	if _, err := client.CoreV1().Secrets("lint").Update(ctx, rotated, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("rotate Secret: %v", err)
	}
	assertRegistryCredentials(t, kc, "registry.example.com", "old-user", "old-pass")
}

func TestRegistryKeychainFromClientRejectsInvalidSecrets(t *testing.T) {
	tests := []struct {
		name   string
		secret *corev1.Secret
	}{
		{name: "missing"},
		{name: "wrong type", secret: &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "regcred", Namespace: "lint"},
			Type:       corev1.SecretTypeOpaque,
		}},
		{name: "missing docker config", secret: &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "regcred", Namespace: "lint"},
			Type:       corev1.SecretTypeDockerConfigJson,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var objects []runtime.Object
			if tt.secret != nil {
				objects = append(objects, tt.secret)
			}
			client := fake.NewSimpleClientset(objects...)
			if _, err := registryKeychainFromClient(context.Background(), client, "lint", []string{"regcred"}); err == nil {
				t.Fatal("registryKeychainFromClient error = nil, want configuration error")
			}
		})
	}
}

func dockerSecret(name, registry, username, password string) *corev1.Secret {
	config := fmt.Sprintf(`{"auths":{%q:{"username":%q,"password":%q}}}`, registry, username, password)
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "lint"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(config)},
	}
}

func assertRegistryCredentials(t *testing.T, kc authn.Keychain, registry, wantUsername, wantPassword string) {
	t.Helper()
	ref, err := name.NewRegistry(registry)
	if err != nil {
		t.Fatalf("name.NewRegistry: %v", err)
	}
	authenticator, err := kc.Resolve(ref)
	if err != nil {
		t.Fatalf("keychain Resolve: %v", err)
	}
	auth, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("Authorization: %v", err)
	}
	if auth.Username != wantUsername || auth.Password != wantPassword {
		t.Errorf("credentials = %q/%q, want %q/%q", auth.Username, auth.Password, wantUsername, wantPassword)
	}
}
