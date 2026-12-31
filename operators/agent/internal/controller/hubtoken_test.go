package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
)

func tokenAgent(uid string) *ainselv1alpha1.Agent {
	return &ainselv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "a-tok", Namespace: "default", UID: types.UID(uid)}}
}

func tokenReconciler(objs ...client.Object) *AgentReconciler {
	return &AgentReconciler{
		Client: fake.NewClientBuilder().WithScheme(jobModeScheme()).WithObjects(objs...).Build(),
		Scheme: jobModeScheme(),
	}
}

func getTokenSecret(t *testing.T, r *AgentReconciler) *corev1.Secret {
	t.Helper()
	s := &corev1.Secret{}
	if err := r.Get(context.Background(), types.NamespacedName{Name: "agent-a-tok-hub-token", Namespace: "default"}, s); err != nil {
		t.Fatalf("token secret: %v", err)
	}
	return s
}

func TestHubTokenSecretMintedOnce(t *testing.T) {
	agent := tokenAgent("uid-1")
	r := tokenReconciler(agent)
	if err := r.reconcileHubTokenSecret(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	s := getTokenSecret(t, r)
	first := string(s.Data[agenttoken.SecretKey])
	if !agenttoken.Valid(first, "a-tok") {
		t.Fatalf("minted token %q is not valid for the agent", first)
	}
	if s.Labels[agenttoken.AgentLabel] != "a-tok" {
		t.Errorf("label = %q", s.Labels[agenttoken.AgentLabel])
	}
	if !metav1.IsControlledBy(s, agent) {
		t.Error("the secret is not controlled by the agent")
	}

	// A second reconcile must not rotate it.
	if err := r.reconcileHubTokenSecret(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	if got := string(getTokenSecret(t, r).Data[agenttoken.SecretKey]); got != first {
		t.Fatal("a reconcile rotated the token")
	}
}

func TestHubTokenSecretRepairsMalformedToken(t *testing.T) {
	agent := tokenAgent("uid-1")
	r := tokenReconciler(agent)
	if err := r.reconcileHubTokenSecret(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	s := getTokenSecret(t, r)
	s.Data[agenttoken.SecretKey] = []byte("not-a-token")
	if err := r.Update(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileHubTokenSecret(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	if got := string(getTokenSecret(t, r).Data[agenttoken.SecretKey]); !agenttoken.Valid(got, "a-tok") {
		t.Fatalf("malformed token was kept: %q", got)
	}
}

// An earlier Agent of the same name left its Secret behind: adopt it, and
// replace the token so the old credential does not carry over.
func TestHubTokenSecretAdoptsStaleSecretWithNewToken(t *testing.T) {
	old := tokenAgent("uid-old")
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "agent-a-tok-hub-token", Namespace: "default",
			Labels: map[string]string{agenttoken.AgentLabel: "a-tok"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "ainsel.dev/v1alpha1", Kind: "Agent", Name: "a-tok", UID: old.UID,
				Controller: ptrTo(true),
			}},
		},
		Data: map[string][]byte{agenttoken.SecretKey: []byte(mustToken(t, "a-tok"))},
	}
	oldToken := string(stale.Data[agenttoken.SecretKey])
	agent := tokenAgent("uid-new")
	r := tokenReconciler(agent, stale)
	if err := r.reconcileHubTokenSecret(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	s := getTokenSecret(t, r)
	if !metav1.IsControlledBy(s, agent) {
		t.Error("the stale secret was not adopted")
	}
	got := string(s.Data[agenttoken.SecretKey])
	if got == oldToken || !agenttoken.Valid(got, "a-tok") {
		t.Fatalf("token after adoption = %q (old %q), want a fresh valid token", got, oldToken)
	}
}

// A Secret of the right name that is not a token Secret for this agent is
// not ours: refuse it rather than let its author choose the credential.
func TestHubTokenSecretRefusesForeignSecret(t *testing.T) {
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-a-tok-hub-token", Namespace: "default"},
		Data:       map[string][]byte{agenttoken.SecretKey: []byte(mustToken(t, "a-tok"))},
	}
	agent := tokenAgent("uid-1")
	r := tokenReconciler(agent, foreign)
	if err := r.reconcileHubTokenSecret(context.Background(), agent); err == nil {
		t.Fatal("a foreign secret was accepted")
	}
	if metav1.IsControlledBy(getTokenSecret(t, r), agent) {
		t.Fatal("a foreign secret was taken over")
	}
}

func TestPlatformSidecarEnvCarriesAgentToken(t *testing.T) {
	t.Setenv("HUB_URL", "http://hub:8080")
	envs := platformSidecarEnv(tokenAgent("uid-1"))
	for _, e := range envs {
		if e.Name == agenttoken.EnvName {
			if e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil || e.ValueFrom.SecretKeyRef.Name != "agent-a-tok-hub-token" {
				t.Fatalf("sidecar agent token = %+v, want a secretKeyRef", e)
			}
			return
		}
	}
	t.Fatal("sidecar env has no agent token")
}

func mustToken(t *testing.T, agent string) string {
	t.Helper()
	tok, err := agenttoken.New(agent)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func ptrTo[T any](v T) *T { return &v }
