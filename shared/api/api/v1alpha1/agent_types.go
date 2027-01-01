package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AgentSpec defines the desired state of an Agent.
type AgentSpec struct {
	DisplayName string        `json:"displayName"`
	Description string        `json:"description,omitempty"`
	ImageRef    AgentImageRef `json:"imageRef"`
	Runtime     AgentRuntime  `json:"runtime"`
	LLM         AgentLLM      `json:"llm"`
	Persona     AgentPersona  `json:"persona"`
	// EnabledTools is this agent's tool grant: names taken from the
	// referenced image's capability catalog (AgentImage.Spec.Tools), or one
	// `mcp__<server>` entry per MCP server the agent effectively has. The
	// runtime enforces it — the operator passes it to the pod as AGENT_TOOLS
	// and the runtime withholds every tool it does not name. Absent or empty
	// grants nothing: the agent runs with no tools. A grant has to be explicit;
	// `hub migrate-enabled-tools` writes the current effective set of agents that
	// predate this rule. Names the image's catalog does not declare and that do
	// not name an effective MCP server are rejected by the hub.
	// +optional
	EnabledTools []string `json:"enabledTools,omitempty"`
	// Skills is this agent's skill selection: ids from the hub's skill library
	// (/skills) whose SKILL.md the agent's pod mounts. Skills are chosen per
	// agent — the image carries none — so absent or empty means the agent runs
	// with no skills. Names the library does not contain are rejected by the
	// hub.
	//
	// The schema accepts any shape for one release: objects stored before the
	// list existed hold the `{items: [...]}` wrapper, and a list-typed schema
	// would make the API server prune it to `{}` on every read, before the
	// chart's migration can rewrite it. See SkillList.
	// +optional
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:pruning:PreserveUnknownFields
	Skills SkillList `json:"skills,omitempty"`
	// MCP explicitly defines the MCP servers this agent connects to at
	// runtime, as resolved definitions (URL + token env reference), not just
	// names. When nil, the agent runs on the referenced image's MCPServers —
	// the shared runtime profile's defaults; once set, the agent's servers
	// replace the image's, and empty Servers means no MCP connections.
	// +optional
	MCP *AgentMCP `json:"mcp,omitempty"`
	// Env holds this agent's environment variable overrides, applied on top of
	// the referenced image's Env — the shared runtime profile's defaults. An
	// entry whose Name matches a profile entry overrides its value; any other
	// name is added for this agent only. Platform-managed names are ignored by
	// the operator. Absent or empty means the agent runs on the profile's
	// defaults alone.
	// +optional
	Env     []AgentEnvVar `json:"env,omitempty"`
	Scaling *AgentScaling `json:"scaling,omitempty"`
	// WorkingHours confines task delivery to a recurring weekly window: while
	// now falls outside it, the hub's delivery paths hand the agent nothing, so
	// pending agent_tasks rows accumulate as a backlog that drains (in id order)
	// when the window next opens. Ingestion and routing are unaffected - nothing
	// is lost outside the window. Nil means the agent may run at any hour.
	// +optional
	WorkingHours *AgentWorkingHours `json:"workingHours,omitempty"`
	// ManagedBy names the external system that authors this resource, e.g.
	// "helm", "gitops", or "plugin". Any non-empty value other than "user"
	// marks the resource externally managed: the hub REST API refuses every
	// mutation with 409 Conflict and the console renders it read-only, so a
	// resource has exactly one authoring source. The one caller that passes is
	// the plugin a "plugin-<id>" value names. Empty means console-managed
	// (equivalent to "user"); no default is set so existing CRs keep their
	// meaning. External managers (kubectl/GitOps/Helm) set or clear it directly;
	// the hub REST API accepts it only as the create-time stamp a plugin-authenticated
	// caller writes for itself ("plugin-<id>", derived from the caller identity,
	// never from another manager's name) and never accepts it on update.
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9.-]{0,62}$`
	ManagedBy      string               `json:"managedBy,omitempty"`
	Memory         *AgentMemory         `json:"memory,omitempty"`
	OllamaCloud    *AgentOllamaCloud    `json:"ollamaCloud,omitempty"`
	OpenCode       *AgentOpenCode       `json:"openCode,omitempty"`
	AlibabaCloud   *AgentAlibabaCloud   `json:"alibabaCloud,omitempty"`
	OpenAI         *AgentOpenAI         `json:"openAI,omitempty"`
	Anthropic      *AgentAnthropic      `json:"anthropic,omitempty"`
	Google         *AgentGoogle         `json:"google,omitempty"`
	CustomProvider *AgentCustomProvider `json:"customProvider,omitempty"`
}

// AgentImageRef references an AgentImage by metadata name in the same namespace.
type AgentImageRef struct {
	Name string `json:"name"`
}

// AgentMCPServer is one MCP server definition this agent connects to at
// runtime: the URL is resolved from the hub's MCP registry at write time,
// so the agent pod is decoupled from later registry edits.
type AgentMCPServer struct {
	// Name is the MCP registry entry name.
	Name string `json:"name"`
	// URL is the MCP server endpoint the agent runtime connects to.
	URL string `json:"url"`
	// TokenFromEnv names the env var on the agent pod whose value is sent
	// as the bearer token. Empty means the server needs no token.
	// +optional
	TokenFromEnv string `json:"tokenFromEnv,omitempty"`
}

// AgentMCP is the agent-scoped MCP selection: Servers replaces (never
// merges with) the referenced image's MCPServers when present.
type AgentMCP struct {
	// Servers lists the MCP servers this agent connects to.
	// +optional
	Servers []AgentMCPServer `json:"servers"`
}

// AgentEnvVar is one per-agent environment variable override.
//
// Unlike Skills and MCP, agent env is a plain list rather than a wrapper with
// nil/empty distinction: entries *merge* over the referenced image's Env by
// name instead of replacing it, so "not configured" and "explicitly none"
// mean the same thing — run on the profile's defaults.
type AgentEnvVar struct {
	// Name is the environment variable name. Matching a name in the
	// referenced image's Env overrides that value for this agent.
	Name string `json:"name"`
	// Value is the variable's value.
	Value string `json:"value"`
	// Secret marks Value as sensitive: the hub API masks it on read, and an
	// empty Value on write means "keep the existing value" — the same
	// contract as AgentImageEnvVar.
	// +optional
	Secret bool `json:"secret,omitempty"`
}

// AgentRuntime holds operator-managed runtime configuration for the agent pod.
// Fields like ImagePullPolicy and Resources are set by the operator or Helm
// bootstrap — they are not exposed via the hub REST API.
type AgentRuntime struct {
	ImagePullPolicy corev1.PullPolicy           `json:"imagePullPolicy,omitempty"`
	Resources       corev1.ResourceRequirements `json:"resources,omitempty"`
	// SecurityHardened controls whether the operator applies pod and container
	// security hardening (readOnlyRootFilesystem, runAsNonRoot, drop ALL
	// capabilities, seccomp RuntimeDefault, etc.) to the agent Deployment.
	// Defaults to true when nil. Set to false to relax hardening for agent
	// images that require it (e.g. sidecar images that must run as root).
	// +optional
	SecurityHardened *bool `json:"securityHardened,omitempty"`
}

// AgentLLMProvider enumerates the supported LLM provider backends.
// The controller translates each provider into the corresponding Pi CLI
// models.json entry and --provider flag.
const (
	AgentLLMProviderOllamaCloud  = "ollama-cloud"
	AgentLLMProviderOpenCode     = "opencode"
	AgentLLMProviderAlibabaCloud = "alibaba-cloud"
	AgentLLMProviderOpenAI       = "openai"
	AgentLLMProviderAnthropic    = "anthropic"
	AgentLLMProviderGoogle       = "google"
	AgentLLMProviderCustom       = "custom"
)

// AgentLLM configures the agent's LLM backend: model, provider, sampling
// parameters, and the vision/context-window/cost overrides written to the
// agent's generated pi models.json.
type AgentLLM struct {
	Model string `json:"model"`
	// Provider selects the LLM backend. It has no default on purpose: an
	// unset or unknown provider fails the reconcile with a Ready=False
	// condition (reason InvalidLLMProvider) instead of silently sending
	// traffic and the API key to a third-party SaaS. The enum rejects any
	// non-empty value outside the list at the API server; the empty value
	// stays schema-valid for one release so stored Agents are not broken
	// by a CRD upgrade, and is rejected by the operator.
	// +optional
	// +kubebuilder:validation:Enum=ollama-cloud;opencode;alibaba-cloud;openai;anthropic;google;custom
	Provider    string   `json:"provider,omitempty"`
	MaxTurns    int      `json:"maxTurns,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"`
	// Vision controls whether pi sends image input. When true, the generated
	// pi models.json advertises "input": ["text", "image"] so pi's media
	// tools attach screenshots and image files; while false pi sends none,
	// even to a model that can see them. The endpoint is never probed: images
	// sent to a model that cannot see them fail the request. Changes take
	// effect when the agent's pod next starts, since the init container
	// copies models.json in at start. Defaults to false.
	// +optional
	Vision *bool `json:"vision,omitempty"`
	// ContextWindow overrides the context window (in tokens) written to the
	// agent's generated models.json. It must match what the actual LLM
	// endpoint enforces, not the model's paper limit: when the declared
	// window exceeds the endpoint's real limit, neither pi's own overflow
	// threshold nor the auto-compact preflight can fire before the endpoint
	// rejects the request with a context-overflow error (e.g. an Ollama
	// server serving a 131072-token context). 0 / unset means the single
	// uniform default of 131072 (128k). Raise it via this field only if the
	// endpoint actually allows more — the controller cannot detect the
	// endpoint's real limit.
	// +optional
	// +kubebuilder:validation:Minimum=1024
	ContextWindow *int `json:"contextWindow,omitempty"`
	// MaxOutputTokens caps the tokens of one model reply, thinking included,
	// written as "maxTokens" to the agent's generated models.json. A reply
	// that reaches the cap is cut off, so a reasoning model on a large task
	// can spend all of it thinking and answer nothing. pi lowers the cap by
	// itself when less room is left in the context window. Unset means pi's
	// default: 16384, or the catalog value for openai, anthropic and google.
	// +optional
	// +kubebuilder:validation:Minimum=1024
	MaxOutputTokens *int `json:"maxOutputTokens,omitempty"`
	// ThinkingLevelMap translates pi's thinking levels (off, minimal, low,
	// medium, high, xhigh, max) into the value the model accepts, written to
	// the model's "thinkingLevelMap" in the generated pi models.json. pi sends
	// its level as the request's reasoning effort, and some models accept only
	// a subset — Qwen4 rejects "medium" with a 400 — so a custom endpoint
	// serving such a model needs, for example, {"medium": "high"}. A level
	// mapped to the empty string is written as null, which pi reads as "this
	// level is unsupported". Levels left out keep the provider's own mapping
	// (the built-in providers and Alibaba Token Plan ship one) or, without
	// one, pass through unchanged. Changes take effect when the agent's pod
	// next starts.
	// +optional
	// +kubebuilder:validation:MaxProperties=7
	// +kubebuilder:validation:XValidation:rule="self.all(k, k in ['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'])",message="thinkingLevelMap keys must be pi thinking levels: off, minimal, low, medium, high, xhigh, max"
	ThinkingLevelMap map[string]string `json:"thinkingLevelMap,omitempty"`
	// ModelLicense records the licence the named model arrives under, as
	// reviewed and accepted by whoever set it — e.g. "Apache-2.0",
	// "Qwen Community License 1.0", "Anthropic Commercial Terms". The
	// operator mirrors the value into status.conditions
	// (ModelLicenseRecorded) and reports the absence, but never verifies the
	// value: a model licence can restrict a deployment by business type
	// while every agent keeps running, and no controller can judge a
	// business model — so flagging an unrecorded licence is honest, while
	// "validating" one would be false comfort. See docs/model-licensing.md.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	ModelLicense string `json:"modelLicense,omitempty"`
	// Cost is the price of this model in USD per million tokens, written to
	// the agent's generated pi models.json so pi can compute usage.cost for
	// every message. Without it pi defaults the cost to zero and the hub's
	// cost figures (conversation rows, token tiles, by-event totals) are all
	// exactly 0. The four rates are priced separately because prompt-cache
	// traffic is billed very differently from plain input (on Anthropic,
	// roughly cacheRead 0.1x / cacheWrite 1.25x of input): a cost derived
	// from an input+output total alone would be wrong in both directions.
	// All four fields are required when the block is set — pi's model schema
	// demands a complete cost object.
	// +optional
	Cost *AgentLLMCost `json:"cost,omitempty"`
}

// AgentLLMCost is a per-million-token price table in USD, mirroring pi's
// ModelCost schema (models.json "cost": {input, output, cacheRead, cacheWrite}).
type AgentLLMCost struct {
	// Input is the USD price per million uncached input tokens.
	Input float64 `json:"input"`
	// Output is the USD price per million output tokens.
	Output float64 `json:"output"`
	// CacheRead is the USD price per million prompt-cache read tokens.
	CacheRead float64 `json:"cacheRead"`
	// CacheWrite is the USD price per million prompt-cache write tokens.
	CacheWrite float64 `json:"cacheWrite"`
}

// AgentPersona points the agent runtime at a persona managed by the hub.
type AgentPersona struct {
	// ID is the ULID of a persona managed by the hub.
	// The agent operator mounts a ConfigMap named persona-<id>
	// (rendered by the hub) at /etc/agent/persona.md.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`
}

// AgentWorkingHours is a weekly window inside which an agent may be handed
// work. It is read as wall-clock time in Timezone, so "09:00-18:00, Mon-Fri"
// means 09:00 where the agent's people are, not 09:00 UTC - which matters
// because every hub pod runs in UTC.
//
// The window repeats on Days; an End earlier than Start is one window that
// crosses midnight (a 22:00-06:00 night shift is a single window, and Tuesday
// 02:00 is still inside Monday's). Outside it the agent's tasks stay queued:
// the hub publishes no due-task ids, so the operator creates no task Job and no
// pod is spawned for held work.
type AgentWorkingHours struct {
	// Timezone is an IANA zone name, e.g. "Europe/Berlin", and the zone Days,
	// Start and End are read in. Empty reads as UTC.
	// +optional
	// +kubebuilder:default=UTC
	Timezone string `json:"timezone,omitempty"`
	// Days are the weekday numbers the window repeats on, numbered as in cron:
	// 0 and 7 are Sunday, 1 is Monday through 6 Saturday. Empty means every day.
	// +optional
	// +kubebuilder:validation:MaxItems=8
	// +listType=set
	Days []int32 `json:"days,omitempty"`
	// Start is the window's wall-clock opening time, "HH:MM".
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^([01][0-9]|2[0-3]):[0-5][0-9]$`
	Start string `json:"start"`
	// End is the window's wall-clock closing time, "HH:MM". It must differ from
	// Start; an End earlier than Start closes the window on the following day.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^([01][0-9]|2[0-3]):[0-5][0-9]$`
	End string `json:"end"`
}

// UsesChatGPTSignIn reports whether the agent authenticates to OpenAI with a
// ChatGPT sign-in rather than an API key. The openAI block only counts when
// openai is the selected provider.
func (a *Agent) UsesChatGPTSignIn() bool {
	return a.Spec.LLM.Provider == AgentLLMProviderOpenAI && a.Spec.OpenAI != nil &&
		a.Spec.OpenAI.AuthMethod == OpenAIAuthMethodChatGPTSignIn
}

// AgentScaling holds the concurrency policy for the agent's task runs. Every
// queued task runs as its own Kubernetes Job — one pod, one task, exit — so
// Replicas is the cap on how many of those Jobs run at once. The agent's
// Deployment exists only as the pod template those Jobs are built from and is
// kept at zero replicas.
type AgentScaling struct {
	// Replicas caps the number of task Jobs running at once for this agent.
	// Each task runs in its own Job, so this is the agent's concurrency limit.
	// Defaults to 1. Set to 0 to stop dispatch: due tasks stay queued.
	// +optional
	// +kubebuilder:validation:Minimum=0
	Replicas *int32 `json:"replicas,omitempty"`
}

// AgentMemory configures the agent's long-term memory. Enabled turns memory
// on; Provider names the memory backend (empty means the platform default).
type AgentMemory struct {
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider,omitempty"`
}

// AgentOllamaCloud configures the Ollama Cloud provider.
// The APIKey is stored in a secret created by the hub backend.
type AgentOllamaCloud struct {
	// APIKeySecretRef references the secret containing the Ollama Cloud API key.
	// The secret must have a key named "api-key".
	APIKeySecretRef *corev1.SecretKeySelector `json:"apiKeySecretRef,omitempty"`
	// BaseURL overrides the provider's API base URL written to the agent's
	// generated models.json. Unset means the built-in URL
	// (https://ollama.com/v1). The endpoint is never probed.
	// +optional
	BaseURL string `json:"baseUrl,omitempty"`
}

// AgentOpenCode configures the OpenCode provider.
// The APIKey is stored in a secret created by the hub backend.
type AgentOpenCode struct {
	// APIKeySecretRef references the secret containing the OpenCode API key.
	// The secret must have a key named "api-key".
	APIKeySecretRef *corev1.SecretKeySelector `json:"apiKeySecretRef,omitempty"`
	// BaseURL overrides the provider's API base URL written to the agent's
	// generated models.json. Unset means the built-in URL
	// (https://opencode.ai/zen/go/v1). The endpoint is never probed.
	// +optional
	BaseURL string `json:"baseUrl,omitempty"`
}

// AgentAlibabaCloud configures the Alibaba Token Plan provider.
// The APIKey is stored in a secret created by the hub backend.
type AgentAlibabaCloud struct {
	// APIKeySecretRef references the secret containing the Alibaba Token Plan API key.
	// The secret must have a key named "api-key".
	APIKeySecretRef *corev1.SecretKeySelector `json:"apiKeySecretRef,omitempty"`
	// BaseURL overrides the provider's API base URL written to the agent's
	// generated models.json — e.g. a different Alibaba MaaS region than the
	// built-in ap-southeast-1 endpoint, or a private compatible-mode
	// endpoint. Unset means the built-in URL
	// (https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1).
	// The endpoint is never probed.
	// +optional
	BaseURL string `json:"baseUrl,omitempty"`
}

// OpenAIAuthMethod selects how an OpenAI agent authenticates.
// +kubebuilder:validation:Enum=APIKey;ChatGPTSignIn
type OpenAIAuthMethod string

const (
	// OpenAIAuthMethodAPIKey uses the API key in APIKeySecretRef.
	OpenAIAuthMethodAPIKey OpenAIAuthMethod = "APIKey"
	// OpenAIAuthMethodChatGPTSignIn uses a ChatGPT subscription through
	// OpenAI's official Sign in with ChatGPT. The credential lives on a
	// per-agent volume the operator creates; no API key is used.
	OpenAIAuthMethodChatGPTSignIn OpenAIAuthMethod = "ChatGPTSignIn"
)

// AgentOpenAI configures the OpenAI provider: an API key, or a ChatGPT
// sign-in. The APIKey is stored in a secret created by the hub backend.
type AgentOpenAI struct {
	// AuthMethod selects API key (default) or ChatGPT sign-in.
	// +optional
	// +kubebuilder:default=APIKey
	AuthMethod OpenAIAuthMethod `json:"authMethod,omitempty"`
	// APIKeySecretRef references the secret containing the OpenAI API key.
	// The secret must have a key named "api-key".
	APIKeySecretRef *corev1.SecretKeySelector `json:"apiKeySecretRef,omitempty"`
	// BaseURL overrides the provider's API base URL written to the agent's
	// generated models.json. Unset means the built-in URL
	// (https://api.openai.com/v1). The endpoint is never probed.
	// +optional
	BaseURL string `json:"baseUrl,omitempty"`
}

// AgentAnthropic configures the Anthropic API provider (API key).
// The APIKey is stored in a secret created by the hub backend.
type AgentAnthropic struct {
	// APIKeySecretRef references the secret containing the Anthropic API key.
	// The secret must have a key named "api-key".
	APIKeySecretRef *corev1.SecretKeySelector `json:"apiKeySecretRef,omitempty"`
	// BaseURL overrides the provider's API base URL written to the agent's
	// generated models.json. Unset means the built-in URL
	// (https://api.anthropic.com). The endpoint is never probed.
	// +optional
	BaseURL string `json:"baseUrl,omitempty"`
}

// AgentGoogle configures the Google Gemini API provider (API key).
// The APIKey is stored in a secret created by the hub backend.
type AgentGoogle struct {
	// APIKeySecretRef references the secret containing the Gemini API key.
	// The secret must have a key named "api-key".
	APIKeySecretRef *corev1.SecretKeySelector `json:"apiKeySecretRef,omitempty"`
	// BaseURL overrides the provider's API base URL written to the agent's
	// generated models.json. Unset means the built-in URL
	// (https://generativelanguage.googleapis.com/v1beta). The endpoint is
	// never probed.
	// +optional
	BaseURL string `json:"baseUrl,omitempty"`
}

// AgentCustomProvider configures a custom LLM provider.
// The URL is the OpenAI-compatible API endpoint and the API key is stored
// in a secret created by the hub backend.
type AgentCustomProvider struct {
	// URL is the base URL of the custom LLM API (e.g. https://api.openai.com/v1).
	URL string `json:"url"`
	// APIKeySecretRef references the secret containing the custom provider API key.
	// The secret must have a key named "api-key".
	APIKeySecretRef *corev1.SecretKeySelector `json:"apiKeySecretRef,omitempty"`
}

// AgentStatus defines the observed state of an Agent.
type AgentStatus struct {
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// Replicas is the number of ready pods, as observed by the operator.
	Replicas int32 `json:"replicas,omitempty"`

	// The four fields below are the queue signal the operator scales on. They
	// are written by the hub, which owns the task store, and read by the
	// operator; everything else in status is operator-owned. Both writers patch
	// only their own fields, so neither clobbers the other.

	// LastInvocation is when the hub last enqueued a task for this agent. It
	// is the idle clock for scaling down: quiet is measured from the last piece
	// of work arriving, not from the last pod exiting.
	LastInvocation *metav1.Time `json:"lastInvocation,omitempty"`

	// PendingTasks is agent_tasks rows waiting to be claimed.
	PendingTasks int32 `json:"pendingTasks,omitempty"`

	// ActiveTasks is agent_tasks rows currently being worked by a task pod.
	// In the per-task Job model a row is only marked claimed by a pod that has
	// already started running it, so this is a live-work count, not a drain
	// signal.
	ActiveTasks int32 `json:"activeTasks,omitempty"`

	// QueueObservedAt is when PendingTasks/ActiveTasks were last measured.
	QueueObservedAt *metav1.Time `json:"queueObservedAt,omitempty"`

	// PendingTaskIDs lists the oldest runnable pending task ids (retry
	// backoff elapsed), oldest first, capped at a fixed size. The operator
	// creates one Job per id, bounded by spec.scaling.replicas. Written by the
	// hub alongside the counts.
	// +optional
	PendingTaskIDs []int64 `json:"pendingTaskIds,omitempty"`

	// Scaling explains the pod count the operator is driving toward. It exists
	// because zero pods is now a valid steady state, and a reader needs to tell
	// "asleep, waiting for work" from "broken".
	// +optional
	Scaling *AgentScalingStatus `json:"scaling,omitempty"`

	// ChatGPTSignIn records the sign-in state of an agent that uses
	// spec.openAI.authMethod: ChatGPTSignIn. Absent for every other agent.
	// +optional
	ChatGPTSignIn *AgentChatGPTSignInStatus `json:"chatGPTSignIn,omitempty"`

	// TaskStartBlocks is the operator's account of tasks whose pod never got as
	// far as a running container: the Job was retired so the concurrency slot
	// went back to the queue, and the task is not dispatched again until
	// BlockedUntil. It lives on status because the Job that held the slot is
	// gone by the time anyone asks why the task still reads QUEUED, and because
	// the hub needs the reason to put on the task row. Operator-owned; the hub
	// reads it and never writes it.
	// +optional
	// +listType=atomic
	TaskStartBlocks []AgentTaskStartBlock `json:"taskStartBlocks,omitempty"`

	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// AgentChatGPTSignInStatus is the operator's record of an agent's ChatGPT
// sign-in. It lives in status, not on the Jobs that observed it, because
// finished Jobs are retired or age out and must not take the record along.
type AgentChatGPTSignInStatus struct {
	// SignedInAt is when the last sign-in succeeded.
	// +optional
	SignedInAt *metav1.Time `json:"signedInAt,omitempty"`
	// SignInFailedAt is when a pod last found the sign-in unusable (its
	// check exited with "sign-in required"). Later than SignedInAt means
	// the agent needs a new sign-in.
	// +optional
	SignInFailedAt *metav1.Time `json:"signInFailedAt,omitempty"`
	// LastVerifiedAt is when a pod last confirmed (and if needed refreshed)
	// the sign-in.
	// +optional
	LastVerifiedAt *metav1.Time `json:"lastVerifiedAt,omitempty"`
	// HandledSession is the last sign-in session the operator acted on.
	// +optional
	HandledSession string `json:"handledSession,omitempty"`
}

// AgentTaskStartBlock is one task the operator stopped dispatching because its
// pod never started — an image that cannot be pulled, a container config the
// kubelet rejects. The Job is gone by the time this is read; the record is what
// says why.
type AgentTaskStartBlock struct {
	// TaskID is the agent_tasks row whose pod never started.
	TaskID int64 `json:"taskId"`
	// Reason is a stable code for why: the container's waiting reason
	// (ImagePullBackOff, ErrImagePull, CreateContainerConfigError, ...) or
	// PodNeverStarted when no container reported one before the absolute
	// start deadline passed.
	Reason string `json:"reason"`
	// Message is the kubelet's own one-line explanation, safe to show in a UI.
	// +optional
	Message string `json:"message,omitempty"`
	// BlockedAt is when the operator gave up on the pod.
	BlockedAt metav1.Time `json:"blockedAt"`
	// BlockedUntil is when the operator will let the task have a slot again.
	// The block is dropped from status once it passes.
	BlockedUntil metav1.Time `json:"blockedUntil"`
}

// AgentScalingStatus is the operator's account of what it is doing with this
// agent's task Jobs.
type AgentScalingStatus struct {
	// Desired is the number of task Jobs the operator is keeping in flight,
	// bounded by spec.scaling.replicas. Compare with status.replicas (ready
	// pods) to see whether it is still catching up.
	Desired int32 `json:"desired,omitempty"`
	// Reason is a stable code for the decision: JobPerTask (work is running
	// as per-task Jobs) or Capped (more tasks are due than the concurrency
	// cap allows).
	Reason string `json:"reason,omitempty"`
	// Message is a one-line human-readable explanation, safe to show in a UI.
	// +optional
	Message string `json:"message,omitempty"`
}

const (
	AgentConditionReady                 = "Ready"
	AgentConditionDeploymentReady       = "DeploymentReady"
	AgentConditionConsumerReady         = "ConsumerReady"
	AgentConditionMCPDiscoveryComplete  = "MCPDiscoveryComplete"
	AgentConditionPersonaConfigMapReady = "PersonaConfigMapReady"
	AgentConditionImageEnvSecretReady   = "ImageEnvSecretReady"
	AgentConditionDegraded              = "Degraded"
	// AgentConditionModelLicenseRecorded mirrors Agent.spec.llm.modelLicense:
	// False while unset (Reason ModelLicenseUnrecorded), True when recorded.
	// Recording status only — the operator does not verify the licence text.
	AgentConditionModelLicenseRecorded = "ModelLicenseRecorded"
	// AgentConditionTemperatureApplied reports whether spec.llm.temperature
	// reaches the model: True (Reason Applied) for OpenAI-compatible
	// providers, False (Reason TemperatureNotSupported) for providers that
	// run on Pi's built-in providers. Absent while no temperature is set.
	AgentConditionTemperatureApplied = "TemperatureApplied"
	// AgentConditionSignInRequired is True while an agent that uses ChatGPT
	// sign-in has no usable sign-in; the operator dispatches no task while
	// it is True. Absent for agents that do not use sign-in.
	AgentConditionSignInRequired = "SignInRequired"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Display Name",type=string,JSONPath=`.spec.displayName`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Replicas",type=integer,JSONPath=`.status.replicas`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Agent is the Schema for the agents API.
type Agent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentSpec   `json:"spec,omitempty"`
	Status AgentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentList contains a list of Agent.
type AgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Agent `json:"items"`
}
