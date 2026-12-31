package controller

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	"github.com/ainsel-project/ainsel/shared/api/llmprovider"
	sharedpersonas "github.com/ainsel-project/ainsel/shared/api/personas"
	sharedskills "github.com/ainsel-project/ainsel/shared/api/skills"

	"github.com/ainsel-project/ainsel/operators/agent/internal/controller/mcpservers"
)

const (
	// secretHashAnnotation is stamped on the Deployment pod template. When
	// the value changes Kubernetes performs a rolling restart automatically.
	secretHashAnnotation = "ainsel.dev/secret-hash" // #nosec G101 -- annotation key, not a credential
	// personaHashAnnotation is stamped on the Deployment pod template alongside
	// secretHashAnnotation. When the persona ConfigMap data changes, the hash
	// changes, which causes Kubernetes to perform a rolling restart automatically.
	personaHashAnnotation = "ainsel.dev/persona-hash"
	// skillHashAnnotation is stamped on the Deployment pod template alongside
	// secretHashAnnotation and personaHashAnnotation. When the shared skills
	// ConfigMap data changes, the hash changes, which causes Kubernetes to
	// perform a rolling restart automatically so agents pick up skill updates.
	skillHashAnnotation = "ainsel.dev/skill-hash"
	// piModelsHashAnnotation is stamped on the Deployment pod template. The
	// generated pi models.json is copied into the runtime by the setup-pi-models
)

// podPlan carries the pod-template state shared by the render stages of
// reconcileDeployment: the pre-computed volumes, mounts and init containers,
// plus the MCP_SERVERS entries and missing-env diagnostics that buildAgentEnv
// accumulates while the agent container env is rendered. Each stage that hands
// a slice to the rendered template copies it first, so no two consumers share
// the same backing array.
type podPlan struct {
	labels           map[string]string
	imagePullPolicy  corev1.PullPolicy
	securityHardened bool

	// personaCMName and piModelsCMName are the ConfigMaps whose hashes are
	// stamped as rolling-restart annotations on the pod template.
	personaCMName  string
	piModelsCMName string

	podVolumes        []corev1.Volume
	agentVolumeMounts []corev1.VolumeMount
	initContainers    []corev1.Container

	// mcpEntries accumulates the MCP_SERVERS list: the agent's own
	// definitions (or its runtime profile's), plus any sidecar-declared
	// servers and the injected chat sidecar.
	mcpEntries []string

	// missingEnv captures MCP servers whose tokenFromEnv references an
	// env var not defined on the AgentImage. It is populated inside the
	// CreateOrUpdate closure and returned to the caller so the Reconcile
	// loop can set a Degraded condition and emit Warning Events.
	missingEnv []mcpservers.MissingEnvEntry
}

// newPodPlan computes the pod-template state that does not depend on the
// existing Deployment: persona/pi/skills volumes, the setup-pi-models init
// container, and the hardening decision.
func newPodPlan(agent *ainselv1alpha1.Agent, agentName string, img *ainselv1alpha1.AgentImage) *podPlan {
	labels := map[string]string{
		"app.kubernetes.io/name":       agentName,
		"app.kubernetes.io/managed-by": "agent-operator",
		"app.kubernetes.io/component":  "agents",
		"ainsel.dev/agent":             agent.Name,
	}

	imagePullPolicy := agent.Spec.Runtime.ImagePullPolicy
	if imagePullPolicy == "" {
		imagePullPolicy = corev1.PullAlways
	}

	// Determine persona volume source. Hub renders this ConfigMap in
	// the hub namespace using the shared naming helper; see
	// shared/api/personas.PersonaConfigMapName — the single source of truth
	// for the format shared by producer (hub) and consumer (this operator).
	personaCMName := sharedpersonas.PersonaConfigMapName(agent.Spec.Persona.ID)

	agentVolumeMounts := []corev1.VolumeMount{
		{Name: "persona", MountPath: "/etc/agent/", ReadOnly: true},
		{Name: "workspace", MountPath: "/workspace"},
	}
	podVolumes := []corev1.Volume{
		{
			Name: "persona",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: personaCMName},
				},
			},
		},
		{
			Name:         "workspace",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
	}
	var initContainers []corev1.Container

	// Pi config mount. Pi expects ~/.pi/agent/ to be writable (it creates
	// sessions/ etc.), so we use an emptyDir for the directory and an init
	// container to copy models.json from the ConfigMap into it.
	piModelsCMName := agentName + "-pi-models"
	podVolumes = append(podVolumes,
		corev1.Volume{
			Name:         "pi-home",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		corev1.Volume{
			Name: "pi-models",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: piModelsCMName},
				},
			},
		},
	)
	agentVolumeMounts = append(agentVolumeMounts, corev1.VolumeMount{
		Name:      "pi-home",
		MountPath: "/home/agent/.pi/agent",
	})
	// Determine whether security hardening is enabled. Defaults to true
	// when spec.runtime.securityHardened is nil.
	securityHardened := agent.Spec.Runtime.SecurityHardened == nil || *agent.Spec.Runtime.SecurityHardened

	// With fsGroup: 1000, emptyDir volumes are group-owned by GID 1000,
	// so the init container (running as UID 1000) can write without chown
	// when hardening is on. When hardening is off, the init container runs
	// as root and chown is needed so UID 1000 can read the copied files.
	setupPiCommand := "cp /var/pi-models/models.json /home/agent/.pi/agent/models.json"
	if !securityHardened {
		setupPiCommand += " && chown 1000:1000 /home/agent/.pi/agent/models.json"
	}
	piInitVolumeMounts := []corev1.VolumeMount{
		{Name: "pi-home", MountPath: "/home/agent/.pi/agent"},
		{Name: "pi-models", MountPath: "/var/pi-models", ReadOnly: true},
	}
	// Skills are sourced from the single shared hub-managed ConfigMap
	// (sharedskills.ConfigMapName). The operator projects only the items this
	// agent selected via spec.skills, so an agent without a selection mounts
	// nothing. Each selected skill key is projected as <id>/SKILL.md so Pi
	// discovers it natively under /home/agent/.pi/agent/skills/<id>/SKILL.md
	// (handled by the init container copy below).
	skills := effectiveSkills(agent)
	if len(skills) > 0 {
		skillItems := make([]corev1.KeyToPath, 0, len(skills))
		for _, id := range skills {
			skillItems = append(skillItems, corev1.KeyToPath{
				Key:  id,
				Path: id + "/SKILL.md",
			})
		}
		podVolumes = append(podVolumes, corev1.Volume{
			Name: "agent-skills",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: sharedskills.ConfigMapName},
					Items:                skillItems,
					// The hub keeps this ConfigMap sized to the skills
					// agents have enabled, and delivery of one skill
					// can lag or fail outright while the shared object
					// is at its size ceiling. Optionality is declared
					// per volume, not per item, so this covers the
					// whole set: a missing key projects nothing and
					// the agent comes up with the skills that did
					// land. Without it the apiserver refuses to set
					// up the volume, so an undelivered skill would
					// wedge every pod that enabled it -- a worse
					// outcome than running without that one skill.
					Optional: ptr.To(true),
				},
			},
		})
		piInitVolumeMounts = append(piInitVolumeMounts, corev1.VolumeMount{
			Name:      "agent-skills",
			MountPath: "/var/agent-skills",
			ReadOnly:  true,
		})
		setupPiCommand += " && cp -r /var/agent-skills/. /home/agent/.pi/agent/skills/"
		if !securityHardened {
			setupPiCommand += " && chown -R 1000:1000 /home/agent/.pi/agent/skills"
		}
	}
	// ChatGPT sign-in: mount the credential volume and link Pi's auth.json to
	// the file on it (see credentials.go). The file is created first so the
	// link never dangles — Pi would replace a dangling link with a plain file
	// in the emptyDir, and the next refresh would be lost with the pod.
	if agent.UsesChatGPTSignIn() {
		podVolumes = append(podVolumes, corev1.Volume{
			Name: credentialVolumeName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: credentialPVCName(agentName)},
			},
		})
		credMount := corev1.VolumeMount{Name: credentialVolumeName, MountPath: signInMountPath}
		agentVolumeMounts = append(agentVolumeMounts, credMount)
		piInitVolumeMounts = append(piInitVolumeMounts, credMount)
		setupPiCommand += " && touch " + signInMountPath + "/auth.json" +
			" && chmod 600 " + signInMountPath + "/auth.json" +
			" && ln -sf " + signInMountPath + "/auth.json /home/agent/.pi/agent/auth.json"
		if !securityHardened {
			// No fsGroup without hardening: hand the volume root (where Pi
			// creates its auth.json lock) and the file to UID 1000.
			setupPiCommand += " && chown 1000:1000 " + signInMountPath + " " + signInMountPath + "/auth.json"
		}
	}
	initContainer := corev1.Container{
		Name:  "setup-pi-models",
		Image: "busybox:1.37",
		Command: []string{
			"sh", "-c",
			setupPiCommand,
		},
		VolumeMounts: piInitVolumeMounts,
	}
	if securityHardened {
		initContainer.SecurityContext = &corev1.SecurityContext{
			RunAsUser:                ptr.To(int64(1000)),
			RunAsNonRoot:             ptr.To(true),
			AllowPrivilegeEscalation: ptr.To(false),
			ReadOnlyRootFilesystem:   ptr.To(true),
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
			},
		}
	}
	initContainers = append(initContainers, initContainer)

	return &podPlan{
		labels:            labels,
		imagePullPolicy:   imagePullPolicy,
		securityHardened:  securityHardened,
		personaCMName:     personaCMName,
		piModelsCMName:    piModelsCMName,
		podVolumes:        podVolumes,
		agentVolumeMounts: agentVolumeMounts,
		initContainers:    initContainers,
	}
}

// reconcileDeployment converges the agent's Deployment, which exists solely as
// the pod template that buildTaskJob renders per-task Jobs from. It is pinned
// to zero replicas — all work runs as Jobs.
func (r *AgentReconciler) reconcileDeployment(ctx context.Context, agent *ainselv1alpha1.Agent, agentName string, img *ainselv1alpha1.AgentImage, podImage string) (*appsv1.Deployment, []mcpservers.MissingEnvEntry, error) {
	plan := newPodPlan(agent, agentName, img)

	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agentName,
			Namespace: agent.Namespace,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, deploy, func() error {
		if err := controllerutil.SetControllerReference(agent, deploy, r.Scheme); err != nil {
			return err
		}

		// The Deployment selector is immutable. Deployments created before
		// app.kubernetes.io/component was added to the labels carry a selector
		// without it; trying to rewrite the selector fails every reconcile
		// with "field is immutable". Preserve the existing selector and only
		// update the pod template — the template labels are a superset of
		// every selector ever emitted, so the preserved selector keeps
		// matching rolled-out pods while the pods gain the component label.
		selector := deploy.Spec.Selector
		if selector == nil {
			selector = &metav1.LabelSelector{MatchLabels: plan.labels}
		}

		deploy.Labels = plan.labels

		agentEnv, err := buildAgentEnv(ctx, agent, agentName, img, plan)
		if err != nil {
			return err
		}

		deploy.Spec = appsv1.DeploymentSpec{
			// Zero forever: work runs as per-task Jobs, never as Deployment
			// pods.
			Replicas: ptr.To(int32(0)),
			Selector: selector,
			Template: r.renderPodTemplate(agent, img, podImage, plan, agentEnv),
		}
		// Inject the sidecar containers composed by buildSidecars. The agent
		// container stays first in the list; sidecars share its network
		// namespace (accessible via localhost).
		deploy.Spec.Template.Spec.Containers = append(
			deploy.Spec.Template.Spec.Containers,
			buildSidecars(agent, agentName, img)...,
		)

		return r.stampPodTemplateAnnotations(ctx, agent, agentName, img, podImage, plan, deploy)
	})
	if err != nil {
		return nil, plan.missingEnv, err
	}
	return deploy, plan.missingEnv, nil
}

// buildAgentEnv renders the agent container's environment. It also fills
// plan.mcpEntries (the MCP_SERVERS value) and plan.missingEnv (token
// references to env vars the AgentImage does not define), both consumed by
// later render stages and the Reconcile loop.
//
// The pieces are appended in a fixed order that is load-bearing: Kubernetes
// resolves duplicate env names last-wins, the reserved-name skip in
// imageProfileEnv depends on the platform vars being appended first, and
// MCP_SERVER_TOKENS uses $(VAR) substitution that only resolves against vars
// declared earlier. Any change here must preserve today's append order.
func buildAgentEnv(ctx context.Context, agent *ainselv1alpha1.Agent, agentName string, img *ainselv1alpha1.AgentImage, plan *podPlan) ([]corev1.EnvVar, error) {
	pp, err := resolvePiProvider(agent)
	if err != nil {
		// Reconcile validates the provider up front; this keeps a caller that
		// skips that check from rendering a Deployment with a wrong provider.
		return nil, err
	}
	envs := []corev1.EnvVar{
		{Name: "AGENT_NAME", Value: agent.Name},
		{Name: "PI_PROVIDER", Value: pp.Name},
		// AINSEL_LLM_MODEL is the provider-neutral runtime model contract
		// (issue #96). OLLAMA_CLOUD_MODEL is written as a transitional alias
		// with the same value for one release, so old runtime images keep
		// working against a new operator and new runtime images work against
		// old operators (the operator and the AgentImage version
		// independently). Remove the alias one release after this lands.
		{Name: "AINSEL_LLM_MODEL", Value: agent.Spec.LLM.Model},
		{Name: "OLLAMA_CLOUD_MODEL", Value: agent.Spec.LLM.Model},
		// AINSEL_LLM_PRICED declares the operator's pricing intent to the
		// runner (issue #339). Pi prices every message from the model's cost
		// block, so a model rendered without one reports a measured $0.00 —
		// the runner needs to be told that the omission means "unpriced" so it
		// can omit costUsd (and the agent_cost_usd_total series) and the hub
		// stores NULL, "not reported". Priced means the Agent spec carries
		// spec.llm.cost (including an explicit all-zero price) or the provider
		// is one of Pi's built-ins, whose own catalog supplies the rates.
		// Written explicitly in both directions; the runner treats an unset
		// value as priced (fail open, so a new runner against an old operator
		// keeps reporting what it reports today).
		{Name: "AINSEL_LLM_PRICED", Value: strconv.FormatBool(llmPriced(agent, pp))},
		{Name: "AGENT_PERSONA_PATH", Value: "/etc/agent/persona.md"},
		{Name: "HUB_URL", Value: resolveHubURL()},
		// HUB_INTERNAL_VALIDATE_SECRET authenticates the runner
		// against the hub's internal endpoints (X-Internal-Token).
		// It is platform-owned: AgentImage declarations are dropped
		// below so image config can never override it (see
		// platformManagedAgentEnv).
		{Name: "HUB_INTERNAL_VALIDATE_SECRET", Value: resolveHubInternalToken()},
		// AINSEL_AGENT_TOKEN is the agent's own hub credential (issue #458),
		// by reference to its token Secret. It is emitted before the MCP
		// entries so MCP_SERVER_TOKENS can substitute $(AINSEL_AGENT_TOKEN).
		agentTokenEnv(agent),
	}
	// Egress proxy vars (issue #356): platform-enforced when the chart
	// enables agentEgress.proxy — imageProfileEnv below drops image/agent
	// entries for these names and reconcileImageEnvSecret writes the
	// canonical values into the image-env Secret. Emitted before the profile
	// env so Kubernetes last-wins resolution keeps the canonical values even
	// for images built against an older operator. The proxy login is the
	// agent's token, emitted above (issue #478).
	envs = append(envs, egressProxyEnvList(true)...)
	envs = append(envs, llmProviderEnv(agent)...)
	envs = append(envs, enabledToolsEnv(agent)...)

	// Inject the effective runtime-profile env vars —
	// the image defaults with this agent's overrides
	// merged in — as explicit entries (not envFrom)
	// so they are eligible for Kubernetes $(VAR)
	// substitution in MCP_SERVER_TOKENS below. Values
	// are sourced from the operator-managed
	// <agent>-image-env Secret built by
	// reconcileImageEnvSecret.
	profileEnv, imageEnvNames := imageProfileEnv(agent, img, agentName)
	envs = append(envs, profileEnv...)

	envs = append(envs, mcpEnv(ctx, agent, img, plan, imageEnvNames)...)
	return envs, nil
}

// llmPriced reports whether the agent's model has a price the runner may
// report as a measurement (issue #339): either the Agent spec declares
// spec.llm.cost — an explicit all-zero price stays a deliberate measured
// zero — or the provider is one of Pi's built-ins, whose own catalog
// supplies the rates even when the spec omits the cost block. Consumed by
// buildAgentEnv to render AINSEL_LLM_PRICED.
func llmPriced(agent *ainselv1alpha1.Agent, pp piProviderConfig) bool {
	return agent.Spec.LLM.Cost != nil || pp.BuiltIn
}

// llmProviderEnv renders the provider API-key secret references and the
// optional max-turns override. Every provider shares one shape: the secret
// defaults to <agent><FallbackSecretSuffix> and is overridden by the block's
// apiKeySecretRef when set. Optional is true only when the provider block is
// absent entirely, so pods start even without a key.
//
// A provider's env is rendered when it predates the llmprovider registry
// (AlwaysRender, keeping existing pod templates unchanged), when its block is
// set, or when it is the agent's selected provider.
func llmProviderEnv(agent *ainselv1alpha1.Agent) []corev1.EnvVar {
	var envs []corev1.EnvVar
	signIn := agent.UsesChatGPTSignIn()
	if signIn {
		envs = append(envs, corev1.EnvVar{Name: "AINSEL_AUTH_METHOD", Value: authMethodEnvValue})
	}
	for _, p := range llmprovider.All() {
		// A ChatGPT sign-in replaces the OpenAI key: Pi prefers
		// OPENAI_API_KEY over a stored sign-in, so the key must not be set.
		if signIn && p.ID == ainselv1alpha1.AgentLLMProviderOpenAI {
			continue
		}
		cred, present := p.Credential(&agent.Spec)
		if !p.AlwaysRender && !present && p.ID != agent.Spec.LLM.Provider {
			continue
		}
		secretName := agent.Name + p.FallbackSecretSuffix
		if present && cred.APIKeySecretRef != nil {
			secretName = cred.APIKeySecretRef.Name
		}
		// Optional while no key is stored, so the pod is not held on a
		// missing secret. Legacy providers keep their historical rule
		// (optional only without a block) so their pod templates stay
		// unchanged; newer providers can have a block that only sets a
		// gateway baseUrl.
		optional := !present
		if !p.AlwaysRender {
			optional = !present || cred.APIKeySecretRef == nil
		}
		envs = append(envs, corev1.EnvVar{
			Name: p.APIKeyEnv,
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
					Key:                  "api-key",
					Optional:             ptr.To(optional),
				},
			},
		})
	}
	if agent.Spec.LLM.MaxTurns > 0 {
		envs = append(envs, corev1.EnvVar{
			Name:  "OLLAMA_CLOUD_MAX_TURNS",
			Value: fmt.Sprintf("%d", agent.Spec.LLM.MaxTurns),
		})
	}
	return envs
}

// enabledToolsEnv translates the agent's own tool selection into AGENT_TOOLS,
// which the runtime enforces: pi's ainsel-tools extension withholds every tool
// the list does not name. Names are passed through exactly as the agent declares
// them, because the allowlist is matched against runtime tool names — the
// catalog kind is display metadata, and an MCP tool is named
// mcp__<server>__<tool> at runtime. An empty list is passed through as the empty
// string, and the runtime reads that as a grant of nothing: the agent gets no
// tools (issue #368). The operator never widens or narrows the list — granting
// tools is the hub's and the plugin's job, and `hub migrate-enabled-tools` is
// what gives an existing agent its current set explicitly.
func enabledToolsEnv(agent *ainselv1alpha1.Agent) []corev1.EnvVar {
	return []corev1.EnvVar{{Name: "AGENT_TOOLS", Value: strings.Join(agent.Spec.EnabledTools, ",")}}
}

// imageProfileEnv renders the effective runtime-profile env vars as explicit
// entries sourced from the operator-managed <agentName>-image-env Secret, and
// returns the set of names defined (imageEnvNames), consumed by the
// MCP_SERVER_TOKENS substitution. Platform-managed names are skipped: their
// canonical values were already appended by the caller, and skipping here
// prevents the image entry (added later, wins in k8s) from overriding them.
func imageProfileEnv(agent *ainselv1alpha1.Agent, img *ainselv1alpha1.AgentImage, agentName string) ([]corev1.EnvVar, map[string]bool) {
	profileEnv := effectiveEnv(agent, img)
	imageEnvNames := make(map[string]bool, len(profileEnv))
	managedEnv := platformManagedAgentEnv()
	var envs []corev1.EnvVar
	for _, e := range profileEnv {
		if _, reserved := managedEnv[e.Name]; reserved || e.Name == agenttoken.EnvName {
			continue
		}
		envs = append(envs, corev1.EnvVar{
			Name: e.Name,
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: agentName + "-image-env"},
					Key:                  e.Name,
				},
			},
		})
		imageEnvNames[e.Name] = true
	}
	return envs, imageEnvNames
}

// mcpEnv fills plan.mcpEntries (the agent's own MCP definitions or the
// referenced image's servers, plus sidecar-declared servers and the injected
// chat-mcp entry) and renders the MCP_SERVERS and MCP_SERVER_TOKENS entries.
// Token references use $(VAR) substitution against imageEnvNames — the image
// env entries must have been appended before the returned entries, which is
// why this runs last. Servers whose tokenFromEnv is missing from the image
// env are skipped; the controller logs them and records them in
// plan.missingEnv so a future Degraded condition can surface the
// misconfiguration to the user.
func mcpEnv(ctx context.Context, agent *ainselv1alpha1.Agent, img *ainselv1alpha1.AgentImage, plan *podPlan, imageEnvNames map[string]bool) []corev1.EnvVar {
	// Inject the effective MCP server URLs: the agent's
	// own definitions (explicit override, empty = none)
	// or the referenced image's servers (legacy).
	// Also append any MCP servers configured on the AgentImage.
	for _, s := range effectiveMCPServers(agent, img) {
		plan.mcpEntries = append(plan.mcpEntries, fmt.Sprintf("%s=%s", s.Name, s.URL))
	}
	// Append MCP entries for sidecar containers that declare an MCP path.
	for _, sc := range img.Spec.Sidecars {
		if sc.MCPPath == "" {
			continue
		}
		port := sc.Port
		if port == 0 {
			port = 8080
		}
		plan.mcpEntries = append(plan.mcpEntries, fmt.Sprintf("%s=http://localhost:%d%s", sc.Name, port, sc.MCPPath))
	}
	// Inject the chat-mcp sidecar entry unless the AgentImage
	// already defines one or CHAT_MCP_IMAGE is unset.
	plan.mcpEntries = append(plan.mcpEntries, chatMCPEntry(img)...)
	envs := []corev1.EnvVar{
		{Name: "MCP_SERVERS", Value: mcpservers.EnvValue(mcpservers.DedupeEntries(plan.mcpEntries))},
	}
	tokenValue, me := mcpservers.TokenEnvValueWithPlatform(effectiveMCPServers(agent, img), imageEnvNames, resolveHubURL())
	if len(me) > 0 {
		plan.missingEnv = append(plan.missingEnv, me...)
		var descs []string
		for _, m := range me {
			descs = append(descs, fmt.Sprintf("%s -> %s", m.ServerName, m.EnvVarName))
		}
		logf.FromContext(ctx).Info(
			"MCP server token references env var that is not defined on the AgentImage; skipping",
			"agent", agent.Name,
			"missing", strings.Join(descs, ", "),
		)
	}
	if tokenValue != "" {
		envs = append(envs, corev1.EnvVar{
			Name:  "MCP_SERVER_TOKENS",
			Value: tokenValue,
		})
	}
	return envs
}

// renderPodTemplate assembles the pod template from the plan and the rendered
// agent-container env. The hardening branches copy the plan's slices before
// appending, so the plan itself is never mutated.
func (r *AgentReconciler) renderPodTemplate(agent *ainselv1alpha1.Agent, img *ainselv1alpha1.AgentImage, podImage string, plan *podPlan, agentEnv []corev1.EnvVar) corev1.PodTemplateSpec {
	// Build pod securityContext based on the securityHardened flag.
	var podSecContext *corev1.PodSecurityContext
	if plan.securityHardened {
		podSecContext = &corev1.PodSecurityContext{
			RunAsNonRoot: ptr.To(true),
			RunAsUser:    ptr.To(int64(1000)),
			RunAsGroup:   ptr.To(int64(1000)),
			FSGroup:      ptr.To(int64(1000)),
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeRuntimeDefault,
			},
		}
	} else {
		podSecContext = &corev1.PodSecurityContext{
			FSGroup: ptr.To(int64(1000)),
		}
	}

	// Build volumes, adding /tmp emptyDir when hardening is on.
	// Copy the slice to avoid mutating the shared backing array.
	deployVolumes := append([]corev1.Volume{}, plan.podVolumes...)
	if plan.securityHardened {
		deployVolumes = append(deployVolumes, corev1.Volume{
			Name:         "tmp",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
	}

	// Build agent container volume mounts, adding /tmp when hardening is on.
	// Copy the slice to avoid mutating the shared backing array.
	agentMounts := append([]corev1.VolumeMount{}, plan.agentVolumeMounts...)
	if plan.securityHardened {
		agentMounts = append(agentMounts, corev1.VolumeMount{
			Name:      "tmp",
			MountPath: "/tmp",
		})
	}

	// Build agent container securityContext.
	var agentSecContext *corev1.SecurityContext
	if plan.securityHardened {
		agentSecContext = &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptr.To(false),
			ReadOnlyRootFilesystem:   ptr.To(true),
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
			},
		}
	}
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels: plan.labels,
		},
		Spec: corev1.PodSpec{
			SecurityContext:               podSecContext,
			TerminationGracePeriodSeconds: ptr.To(r.gracePeriod()),
			InitContainers:                plan.initContainers,
			Containers: []corev1.Container{
				{
					Name:            "agent",
					Image:           podImage,
					ImagePullPolicy: plan.imagePullPolicy,
					Resources:       agent.Spec.Runtime.Resources,
					SecurityContext: agentSecContext,
					Ports: []corev1.ContainerPort{
						{Name: "health", ContainerPort: 8080, Protocol: corev1.ProtocolTCP},
						{Name: "metrics", ContainerPort: 9090, Protocol: corev1.ProtocolTCP},
					},
					Env:          agentEnv,
					VolumeMounts: agentMounts,
				},
			},
			Volumes: deployVolumes,
		},
	}
}

// stampPodTemplateAnnotations writes the rolling-restart trigger
// annotations on the pod template. The annotation keys and the hash input
// orderings are load-bearing: changing either re-restarts every agent pod on
// upgrade.
func (r *AgentReconciler) stampPodTemplateAnnotations(ctx context.Context, agent *ainselv1alpha1.Agent, agentName string, img *ainselv1alpha1.AgentImage, podImage string, plan *podPlan, deploy *appsv1.Deployment) error {
	// Compute a stable hash of all referenced secrets and annotate the
	// pod template. When a secret changes, the hash changes, which causes
	// Kubernetes to perform a rolling restart automatically.
	// The hub token joins the hash so a rotated token (its Secret deleted and
	// minted again) rolls the pods onto the new one.
	hashRefs := append(llmSecretHashRefs(agent), hubTokenSecretRef(agent))
	hash, err := r.computeSecretHash(ctx, agent.Namespace, hashRefs, agentName+"-image-env")
	if err != nil {
		return fmt.Errorf("computing secret hash: %w", err)
	}
	if deploy.Spec.Template.Annotations == nil {
		deploy.Spec.Template.Annotations = map[string]string{}
	}
	deploy.Spec.Template.Annotations[secretHashAnnotation] = hash

	// Compute a stable hash of the persona ConfigMap data and annotate
	// the pod template. When the hub updates the persona ConfigMap, the
	// hash changes, which causes Kubernetes to perform a rolling restart
	// automatically so the agent picks up the new persona.
	personaHash, err := r.computeConfigMapHash(ctx, agent.Namespace, plan.personaCMName)
	if err != nil {
		return fmt.Errorf("computing persona hash: %w", err)
	}
	deploy.Spec.Template.Annotations[personaHashAnnotation] = personaHash

	// Compute a stable hash of the generated pi models.json and annotate
	// the pod template. The flag lives in the ConfigMap, not the pod spec,
	// so without this an agent that is already awake keeps advertising the
	// old model capabilities — notably spec.llm.vision, which pi only reads
	// at startup.
	piModelsHash, err := r.computeConfigMapHash(ctx, agent.Namespace, plan.piModelsCMName)
	if err != nil {
		return fmt.Errorf("computing pi models hash: %w", err)
	}
	deploy.Spec.Template.Annotations[piModelsHashAnnotation] = piModelsHash

	// Compute a stable hash of the shared skills ConfigMap data and
	// annotate the pod template. When the hub updates a skill, the hash
	// changes, which causes Kubernetes to perform a rolling restart
	// automatically so the agent picks up the new skill content.
	if len(effectiveSkills(agent)) > 0 {
		skillHash, err := r.computeSkillsHash(ctx, agent.Namespace)
		if err != nil {
			return fmt.Errorf("computing skill hash: %w", err)
		}
		deploy.Spec.Template.Annotations[skillHashAnnotation] = skillHash
	}

	// Resolve the image digest from the container registry and annotate
	// the pod template. When a mutable tag (e.g. :dev) is rebuilt, the
	// digest changes, which causes Kubernetes to perform a rolling
	// restart so agents pick up the new image automatically.
	if digest, err := resolveImageDigest(ctx, podImage, r.InsecureRegistries); err != nil {
		// Non-blocking by design: a registry outage or an unsupported registry
		// must never stop the Deployment from reconciling. But the lost restart
		// trigger is invisible from the outside — the agent just keeps running
		// the old image — so surface it as a Warning event on the Agent.
		logf.FromContext(ctx).Error(err, "could not resolve image digest; skipping restart annotation",
			"image", podImage)
		if r.Recorder != nil {
			r.Recorder.Eventf(agent, corev1.EventTypeWarning, "ImageDigestResolutionFailed",
				"Could not resolve image digest for %s; restart-on-rebuild annotation skipped: %v", podImage, err)
		}
	} else {
		deploy.Spec.Template.Annotations[imageDigestAnnotation] = digest
	}
	return nil
}

// llmSecretHashRefs lists the provider key secrets whose content feeds the
// pod template's secret hash, so a rotated key rolls the pods. The list and
// its order are load-bearing: changing either changes every agent's hash and
// re-restarts every agent pod on upgrade.
func llmSecretHashRefs(agent *ainselv1alpha1.Agent) []corev1.SecretKeySelector {
	// Providers that predate the registry come first, in registry order, so
	// their refs keep the positions they had before newer providers existed.
	ordered := llmprovider.All()
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].AlwaysRender && !ordered[j].AlwaysRender })
	var hashRefs []corev1.SecretKeySelector
	for _, p := range ordered {
		cred, present := p.Credential(&agent.Spec)
		switch {
		case present && cred.APIKeySecretRef != nil:
			hashRefs = append(hashRefs, *cred.APIKeySecretRef)
		case p.AlwaysRender || present:
			// Providers that predate the registry always contribute their
			// fallback secret; newer ones only once their block is set, so
			// adding a provider never changes existing agents' hashes.
			fallback := corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: agent.Name + p.FallbackSecretSuffix},
				Key:                  "api-key",
			}
			if p.ID == ainselv1alpha1.AgentLLMProviderCustom {
				fallback.Optional = ptr.To(true)
			}
			hashRefs = append(hashRefs, fallback)
		}
	}
	return hashRefs
}
