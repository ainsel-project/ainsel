package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
)

// The agent's own hub credential (issue #458). Every Agent gets a token of its
// own, kept in an Agent-owned Secret, so the hub can tell which agent is
// calling from the credential instead of trusting the name the caller states.
// The token reaches the pod by secretKeyRef only, never as a literal in the pod
// spec, and is minted once: reconciles never rotate it. Deleting the Secret is
// the rotation — the next reconcile mints a new one, and the secret hash on the
// pod template rolls a long-running Deployment onto it.

// reconcileHubTokenSecret makes sure the agent's token Secret exists and holds
// a well-formed token for this agent. An existing valid token is kept as is.
//
// A Secret of that name the Agent does not control is handled by its label:
//   - labelled for this agent name, it is a token Secret left behind by an
//     earlier Agent of the same name (deleted and recreated before garbage
//     collection removed it). It is adopted and its token replaced, so a
//     credential never outlives the Agent object it was minted for.
//   - otherwise it is refused, not taken over: it is not ours to rewrite, and
//     using its value would let whoever wrote it choose the agent's credential.
func (r *AgentReconciler) reconcileHubTokenSecret(ctx context.Context, agent *ainselv1alpha1.Agent) error {
	name := agenttoken.SecretName(agent.Name)
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: agent.Namespace}, existing)
	stale := false
	switch {
	case err == nil:
		if !metav1.IsControlledBy(existing, agent) {
			if existing.Labels[agenttoken.AgentLabel] != agent.Name {
				return fmt.Errorf("hub token secret %s exists but does not belong to agent %s", name, agent.Name)
			}
			stale = true
			break
		}
		if agenttoken.Valid(string(existing.Data[agenttoken.SecretKey]), agent.Name) &&
			existing.Labels[agenttoken.AgentLabel] == agent.Name {
			return nil
		}
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("reading hub token secret: %w", err)
	}

	token, err := agenttoken.New(agent.Name)
	if err != nil {
		return err
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: agent.Namespace}}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		if stale {
			// The previous Agent's ownership goes with its token.
			secret.OwnerReferences = nil
			secret.Data = nil
		}
		if err := controllerutil.SetControllerReference(agent, secret, r.Scheme); err != nil {
			return err
		}
		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}
		secret.Labels[agenttoken.AgentLabel] = agent.Name
		// Keep a valid token that only lacked the label; mint otherwise.
		if !agenttoken.Valid(string(secret.Data[agenttoken.SecretKey]), agent.Name) {
			secret.Data = map[string][]byte{agenttoken.SecretKey: []byte(token)}
		}
		secret.Type = corev1.SecretTypeOpaque
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconciling hub token secret: %w", err)
	}
	return nil
}

// agentTokenEnv is the env entry that hands the agent its token: a reference
// to the agent's token Secret, never the value itself.
func agentTokenEnv(agent *ainselv1alpha1.Agent) corev1.EnvVar {
	return corev1.EnvVar{
		Name: agenttoken.EnvName,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: agenttoken.SecretName(agent.Name)},
				Key:                  agenttoken.SecretKey,
			},
		},
	}
}

// hubTokenSecretRef is the token Secret as an entry of the pod's secret hash,
// so a rotated token rolls a Deployment-mode agent.
func hubTokenSecretRef(agent *ainselv1alpha1.Agent) corev1.SecretKeySelector {
	return corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: agenttoken.SecretName(agent.Name)},
		Key:                  agenttoken.SecretKey,
	}
}
