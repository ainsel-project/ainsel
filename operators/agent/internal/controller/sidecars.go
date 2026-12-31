package controller

import (
	"fmt"
	"os"

	corev1 "k8s.io/api/core/v1"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
)

// resolveChatMCPImage returns the container image for the chat-mcp sidecar.
// The operator reads CHAT_MCP_IMAGE from its own environment; the chart
// injects it on the operator Deployment. When unset the sidecar is not
// injected, keeping the operator safe in environments where chat is not
// configured.
func resolveChatMCPImage() string {
	return os.Getenv("CHAT_MCP_IMAGE")
}

// chatMCPEntry returns the MCP_SERVERS entry for the injected chat-mcp
// sidecar, or nothing when the AgentImage already defines a chat MCP server
// or CHAT_MCP_IMAGE is unset.
func chatMCPEntry(img *ainselv1alpha1.AgentImage) []string {
	chatImage := resolveChatMCPImage()
	if chatImage == "" {
		return nil
	}
	for _, sc := range img.Spec.Sidecars {
		if sc.Name == "chat" && sc.MCPPath != "" {
			return nil
		}
	}
	return []string{"chat=http://localhost:8081/mcp"}
}

// buildSidecars composes the sidecar containers of the agent pod: the
// sidecars declared on the AgentImage, plus the injected chat-mcp sidecar
// when CHAT_MCP_IMAGE is set on the operator Deployment.
func buildSidecars(agent *ainselv1alpha1.Agent, agentName string, img *ainselv1alpha1.AgentImage) []corev1.Container {
	var sidecars []corev1.Container
	// Inject sidecar containers declared on the AgentImage. Each sidecar
	// runs alongside the agent runtime in the same pod, sharing the
	// network namespace (accessible via localhost). Sidecar env vars
	// are sourced from the same <agent>-image-env Secret as the main
	// container.
	for _, sc := range img.Spec.Sidecars {
		scPort := sc.Port
		if scPort == 0 {
			scPort = 8080
		}
		sidecarEnv := []corev1.EnvVar{
			{Name: "AGENT_NAME", Value: agent.Name},
			{Name: "PORT", Value: fmt.Sprintf("%d", scPort)},
		}
		// Automatically inject platform-level env vars (HUB_URL,
		// HUB_INTERNAL_VALIDATE_SECRET, and the egress proxy vars when
		// configured) into MCP sidecars so they can communicate with the
		// hub without per-AgentImage manual config. Only inject vars that
		// are not already provided by sc.Env to avoid duplicates — except
		// for the egress proxy names, which are platform-enforced: a
		// sidecar that could set its own HTTPS_PROXY is a one-line bypass
		// of the egress policy (issue #356).
		forced := egressProxyEnforcedNames()
		// The agent token is platform-owned too: a sidecar never supplies
		// its own (an MCP sidecar gets the agent's, below).
		forced[agenttoken.EnvName] = true
		if sc.MCPPath != "" {
			userProvided := make(map[string]bool, len(sc.Env))
			for _, e := range sc.Env {
				userProvided[e.Name] = true
			}
			for _, pe := range platformSidecarEnv(agent) {
				if !userProvided[pe.Name] || forced[pe.Name] {
					sidecarEnv = append(sidecarEnv, pe)
				}
			}
		} else {
			// The enforced proxy names are dropped from sc.Env for every
			// sidecar (below), so a non-MCP sidecar must still receive the
			// canonical values — otherwise the drop would leave it with no
			// proxy URL at all instead of the platform one. Emission order
			// is fixed by egressProxyEnvOrder, and the list is empty when
			// no proxy is configured, keeping the default-off render
			// unchanged. A non-MCP sidecar holds no agent token, so its URL
			// carries no proxy login and the proxy refuses its tunnels
			// (issue #478): it cannot say whose allow-list applies.
			sidecarEnv = append(sidecarEnv, egressProxyEnvList(false)...)
		}
		for _, e := range sc.Env {
			if forced[e.Name] {
				// Dropped: the platform entry above carries the
				// canonical proxy value.
				continue
			}
			sidecarEnv = append(sidecarEnv, corev1.EnvVar{
				Name: e.Name,
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: agentName + "-image-env"},
						Key:                  e.Name,
					},
				},
			})
		}
		sidecars = append(sidecars, corev1.Container{
			Name:  sc.Name,
			Image: sc.Image,
			Env:   sidecarEnv,
		})
	}
	// Inject the chat-mcp sidecar so every agent can reply to chat
	// messages without per-AgentImage configuration, but only when
	// CHAT_MCP_IMAGE is configured on the operator Deployment. Skip
	// if the AgentImage already defines a "chat" sidecar (backward compat).
	chatImage := resolveChatMCPImage()
	chatDefined := false
	for _, sc := range img.Spec.Sidecars {
		if sc.Name == "chat" {
			chatDefined = true
			break
		}
	}
	if chatImage != "" && !chatDefined {
		chatSidecarEnv := []corev1.EnvVar{
			{Name: "AGENT_NAME", Value: agent.Name},
			{Name: "PORT", Value: "8081"},
		}
		chatSidecarEnv = append(chatSidecarEnv, platformSidecarEnv(agent)...)
		sidecars = append(sidecars, corev1.Container{
			Name:  "chat",
			Image: chatImage,
			Env:   chatSidecarEnv,
		})
	}
	return sidecars
}
