package agenttokens

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
)

func tokenSecret(t *testing.T, agent string, labelled bool) (*corev1.Secret, string) {
	t.Helper()
	tok, err := agenttoken.New(agent)
	if err != nil {
		t.Fatal(err)
	}
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: agenttoken.SecretName(agent), Namespace: "ns"},
		Data:       map[string][]byte{agenttoken.SecretKey: []byte(tok)},
	}
	if labelled {
		s.Labels = map[string]string{agenttoken.AgentLabel: agent}
	}
	return s, tok
}

func newVerifier(objs ...client.Object) (*Verifier, client.Client) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return New(c, "ns"), c
}

func TestVerifyAcceptsTheAgentsToken(t *testing.T) {
	s, tok := tokenSecret(t, "a-1", true)
	v, _ := newVerifier(s)
	agent, err := v.Verify(context.Background(), tok)
	if err != nil || agent != "a-1" {
		t.Fatalf("Verify = %q, %v", agent, err)
	}
}

func TestVerifyRejects(t *testing.T) {
	s1, tok1 := tokenSecret(t, "a-1", true)
	unlabelled, tokU := tokenSecret(t, "a-2", false)
	v, _ := newVerifier(s1, unlabelled)
	other, _ := agenttoken.New("a-1") // well-formed, wrong secret
	stray, _ := agenttoken.New("a-none")
	// a-1's secret presented under a-3's name
	forged := "agt.a-3" + tok1[len("agt.a-1"):]
	for name, tok := range map[string]string{
		"shared secret":     "the-shared-internal-secret",
		"empty":             "",
		"wrong secret":      other,
		"no token secret":   stray,
		"unlabelled secret": tokU,
		"renamed token":     forged,
	} {
		if agent, err := v.Verify(context.Background(), tok); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Verify = %q, %v; want ErrInvalid", name, agent, err)
		}
	}
}

// Rotating is deleting the Secret and letting the operator mint a new one.
// The old token stops working once its cache entry expires.
func TestVerifyFollowsRotationAfterTTL(t *testing.T) {
	s, oldTok := tokenSecret(t, "a-1", true)
	v, c := newVerifier(s)
	now := time.Unix(1000, 0)
	v.now = func() time.Time { return now }
	if _, err := v.Verify(context.Background(), oldTok); err != nil {
		t.Fatal(err)
	}

	newTok, _ := agenttoken.New("a-1")
	s.Data[agenttoken.SecretKey] = []byte(newTok)
	if err := c.Update(context.Background(), s); err != nil {
		t.Fatal(err)
	}

	// Within the TTL the old token is still trusted from the cache.
	now = now.Add(DefaultTTL / 2)
	if _, err := v.Verify(context.Background(), oldTok); err != nil {
		t.Fatalf("old token inside the TTL: %v", err)
	}
	// The new token is accepted at once.
	if _, err := v.Verify(context.Background(), newTok); err != nil {
		t.Fatalf("new token: %v", err)
	}
	// After the TTL, the old one is rejected.
	now = now.Add(DefaultTTL)
	if _, err := v.Verify(context.Background(), oldTok); !errors.Is(err, ErrInvalid) {
		t.Fatalf("old token after the TTL: %v, want ErrInvalid", err)
	}
}

func TestVerifyForgetsDeletedAgent(t *testing.T) {
	s, tok := tokenSecret(t, "a-1", true)
	v, c := newVerifier(s)
	now := time.Unix(1000, 0)
	v.now = func() time.Time { return now }
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	now = now.Add(DefaultTTL + time.Second)
	if _, err := v.Verify(context.Background(), tok); !errors.Is(err, ErrInvalid) {
		t.Fatalf("token of a deleted agent: %v, want ErrInvalid", err)
	}
}
