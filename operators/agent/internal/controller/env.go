package controller

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ainsel-project/ainsel/shared/api/agenttoken"
	ainselv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	"github.com/ainsel-project/ainsel/shared/api/llmprovider"
	sharedskills "github.com/ainsel-project/ainsel/shared/api/skills"
)

type piProviderConfig struct {
	// Name is the provider key in Pi's models.json and the --provider flag value.
	Name string
	// API is the Pi API type written to models.json ("openai-completions", ...).
	API string
	// BuiltIn marks one of Pi's own providers: models.json then carries only
	// the key, BaseURLOverride and per-model overrides (see llmprovider.Provider.PiBuiltIn).
	BuiltIn bool
	// BaseURLOverride is the provider block's baseUrl, empty when unset.
	BaseURLOverride string
	// BaseURL is the provider's API base URL.
	BaseURL string
	// APIKeyEnv is the environment variable name that holds the API key.
	APIKeyEnv string
	// Compat is an optional JSON object string for Pi model compat flags.
	Compat string
	// ProviderCompat is an optional JSON object string emitted at the
	// provider level in models.json (e.g. supportsDeveloperRole, maxTokensField).
	ProviderCompat string
	// ModelCompat is an optional JSON object string emitted at the model
	// level in models.json (e.g. thinkingFormat).
	ModelCompat string
	// ThinkingLevelMap is an optional JSON object string that maps pi
	// thinking levels to provider-specific values.
	ThinkingLevelMap string
}

// piLLMProviderAllowedValues lists the accepted spec.llm.provider values, in
// the order they should appear in error messages. It is the llmprovider
// registry's order, which the CRD enum on AgentLLM.Provider must match
// (TestAgentCRDProviderEnumAndBaseURLs).
var piLLMProviderAllowedValues = llmprovider.IDs()

// resolvePiProvider returns the Pi CLI provider configuration for the
// agent's LLM provider, from the llmprovider registry. The provider must be
// set explicitly on the Agent: there is deliberately no fallback to a
// built-in provider. An unset or unknown provider is an error, not a
// default — silently landing on ollama-cloud would send the agent's API key
// and prompt traffic to a third-party SaaS the user never chose (issue #96).
// The CRD enum rejects unknown non-empty values at the API server; this
// check also covers Agents stored before the enum landed, and the empty
// value.
//
// Each built-in provider's base URL may be overridden per agent via the
// provider block's baseUrl field (e.g. a different Alibaba MaaS region);
// custom providers take their URL from spec.customProvider.url.
func resolvePiProvider(agent *ainselv1alpha1.Agent) (piProviderConfig, error) {
	if agent.Spec.LLM.Provider == "" {
		return piProviderConfig{}, fmt.Errorf(
			"spec.llm.provider is required: set it to one of %s", strings.Join(piLLMProviderAllowedValues, ", "))
	}
	p, ok := llmprovider.Lookup(agent.Spec.LLM.Provider)
	if !ok {
		return piProviderConfig{}, fmt.Errorf(
			"spec.llm.provider %q is unknown: must be one of %s", agent.Spec.LLM.Provider, strings.Join(piLLMProviderAllowedValues, ", "))
	}
	cred, _ := p.Credential(&agent.Spec)
	return piProviderConfig{
		Name:             p.PiName,
		API:              p.PiAPI,
		BuiltIn:          p.PiBuiltIn,
		BaseURLOverride:  cred.BaseURL,
		BaseURL:          p.BaseURL(&agent.Spec),
		APIKeyEnv:        p.APIKeyEnv,
		Compat:           p.Compat,
		ProviderCompat:   p.ProviderCompat,
		ModelCompat:      p.ModelCompat,
		ThinkingLevelMap: p.ThinkingLevelMap,
	}, nil
}

// piDefaultContextWindow is the context window (in tokens) written to the
// agent's generated models.json when the Agent spec does not set
// spec.llm.contextWindow. It is deliberately a single uniform value, not a
// per-model or per-provider detection: the controller never queries the
// endpoint, and "auto" implies a certainty the code does not have. The value
// must reflect what the actual endpoint enforces — if it is declared larger
// than the endpoint's real limit, the context overflows before any compaction
// can trigger (pi's own threshold and the auto-compact preflight are both
// relative to the declared window; declaring too large silently disables
// compaction until the endpoint errors, while declaring too small only makes
// compaction fire early, which is harmless). 131072 (128k) is the safe
// fallback: most endpoints (Ollama, llama.cpp, LM Studio, gpt-oss on Ollama
// Cloud) enforce exactly that. Endpoints that allow more declare the larger
// window via spec.llm.contextWindow.
const piDefaultContextWindow = 131072

// resolveHubURL returns the hub backend REST API URL that MCP sidecars
// (e.g. the chat-mcp sidecar) use to proxy requests back to the hub. The
// operator reads HUB_URL from its own environment; the chart injects it
// on the operator Deployment.
func resolveHubURL() string {
	if v := os.Getenv("HUB_URL"); v != "" {
		return v
	}
	return ""
}

// resolveHubInternalToken returns the shared secret that MCP sidecars use
// to bypass OIDC auth on the hub backend. The operator reads
// HUB_INTERNAL_VALIDATE_SECRET from its own environment; the chart injects
// it on the operator Deployment.
func resolveHubInternalToken() string {
	return os.Getenv("HUB_INTERNAL_VALIDATE_SECRET")
}

// egressProxyEnvOrder is the fixed emission order of the egress proxy env
// vars. Pod templates must be deterministic across reconciles, so the proxy
// vars are never emitted by iterating a map.
var egressProxyEnvOrder = []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy"}

// resolveEgressProxy returns the forward-proxy URL for agent egress (e.g.
// "http://agent-egress-proxy:3128") and the NO_PROXY list to pair with it.
// The chart injects EGRESS_PROXY_URL / EGRESS_NO_PROXY on the operator
// Deployment when agentEgress.proxy.enabled (issue #356); unset means no
// proxy policy and every helper below stays a no-op so existing renders are
// unchanged.
func resolveEgressProxy() (string, string) {
	return os.Getenv("EGRESS_PROXY_URL"), os.Getenv("EGRESS_NO_PROXY")
}

// egressProxyEnv returns the proxy env vars the platform enforces when an
// egress proxy is configured, or nil when it is not. Both cases are set for
// each name; mixed case because clients disagree on which they read (curl
// and Go's httpproxy honor the uppercase names, some Python/Node stacks only
// the lowercase ones). NO_PROXY may legitimately be empty (no bypasses).
func egressProxyEnv() map[string]string {
	url, noProxy := resolveEgressProxy()
	if url == "" {
		return nil
	}
	return map[string]string{
		"HTTP_PROXY":  url,
		"HTTPS_PROXY": url,
		"http_proxy":  url,
		"https_proxy": url,
		"NO_PROXY":    noProxy,
		"no_proxy":    noProxy,
	}
}

// egressProxyEnvList returns egressProxyEnv as env vars in the fixed
// egressProxyEnvOrder, or nil when no proxy is configured.
//
// With withToken the proxy URL carries the agent's own token as the proxy
// password (issue #478): "http://agent:$(AINSEL_AGENT_TOKEN)@proxy:3128".
// Kubernetes expands the reference from the container's AINSEL_AGENT_TOKEN
// entry, which must come earlier in the same env list, so the token never
// appears in the pod spec. The proxy reads the agent from the token and
// enforces that agent's allow-list. Without withToken (a container that holds
// no agent token) the URL is bare and the proxy refuses the container's
// tunnels: it cannot tell whose policy applies.
func egressProxyEnvList(withToken bool) []corev1.EnvVar {
	values := egressProxyEnv()
	if len(values) == 0 {
		return nil
	}
	proxyURL := values["HTTPS_PROXY"]
	if withToken {
		proxyURL = egressProxyURLWithToken(proxyURL)
	}
	envs := make([]corev1.EnvVar, 0, len(egressProxyEnvOrder))
	for _, name := range egressProxyEnvOrder {
		value := values[name]
		if name != "NO_PROXY" && name != "no_proxy" {
			value = proxyURL
		}
		envs = append(envs, corev1.EnvVar{Name: name, Value: value})
	}
	return envs
}

// egressProxyLoginUser is the user name in the proxy URL. The proxy ignores
// it; the token is the password.
const egressProxyLoginUser = "agent"

// egressProxyURLWithToken puts the agent token reference into a proxy URL's
// user info.
func egressProxyURLWithToken(proxyURL string) string {
	scheme, rest, ok := strings.Cut(proxyURL, "://")
	if !ok {
		scheme, rest = "http", proxyURL
	}
	return scheme + "://" + egressProxyLoginUser + ":$(" + agenttoken.EnvName + ")@" + rest
}

// egressProxyEnforcedNames is the set of env names the egress proxy policy
// owns. Like HUB_INTERNAL_VALIDATE_SECRET they are overridden, never merged:
// an image or Agent.spec.env entry that could unset HTTPS_PROXY is a
// one-line bypass of the egress policy (issue #356). Empty when no proxy is
// configured.
func egressProxyEnforcedNames() map[string]bool {
	names := make(map[string]bool, len(egressProxyEnvOrder))
	for name := range egressProxyEnv() {
		names[name] = true
	}
	return names
}

// platformManagedAgentEnv returns env names the platform owns for the agent
// container, mapped to their canonical values. When the operator knows the
// hub internal token, AgentImage env declarations for these names are
// ignored (container env) and overridden (image-env Secret): a mis-set value
// on an image silently breaks auth on the hub internal endpoints and thus
// the whole task claim path (incident 2026-08-07, back then via the legacy
// AGENT_TOKEN name, which has since been removed). The egress proxy vars
// join the set whenever EGRESS_PROXY_URL is set, so no image or agent entry
// can undo the egress policy (issue #356). Returns nil when the platform
// knows none of these so legacy setups keep working unchanged.
func platformManagedAgentEnv() map[string]string {
	out := map[string]string{}
	if token := resolveHubInternalToken(); token != "" {
		out["HUB_INTERNAL_VALIDATE_SECRET"] = token
	}
	for name, value := range egressProxyEnv() {
		out[name] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// platformSidecarEnv returns env vars that the operator automatically
// injects into every sidecar container that declares an MCPPath (i.e. MCP
// sidecars like the chat-mcp sidecar). These are platform-level vars the
// sidecar needs to communicate with the hub; they should not have to be
// configured manually per AgentImage. The egress proxy vars are included
// when configured and are platform-enforced (see
// egressProxyEnforcedNames in sidecars.go).
func platformSidecarEnv(agent *ainselv1alpha1.Agent) []corev1.EnvVar {
	var envs []corev1.EnvVar
	if hubURL := resolveHubURL(); hubURL != "" {
		envs = append(envs, corev1.EnvVar{Name: "HUB_URL", Value: hubURL})
	}
	if token := resolveHubInternalToken(); token != "" {
		envs = append(envs, corev1.EnvVar{Name: "HUB_INTERNAL_VALIDATE_SECRET", Value: token})
	}
	// The agent's own hub token (issue #458): the chat sidecar speaks to the
	// hub for this agent, so it carries the agent's credential.
	envs = append(envs, agentTokenEnv(agent))
	envs = append(envs, egressProxyEnvList(true)...)
	return envs
}

// computeSecretHash builds a stable hash of the data in the referenced secrets.
// If a secret does not exist, a stable sentinel value is used so that when the
// secret is later created the hash changes and triggers a restart.
func (r *AgentReconciler) computeSecretHash(ctx context.Context, namespace string, refs []corev1.SecretKeySelector, envSecretName string) (string, error) {
	h := sha256.New()

	// Sort refs by (Name, Key) so the hash is deterministic regardless of order.
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Name != refs[j].Name {
			return refs[i].Name < refs[j].Name
		}
		return refs[i].Key < refs[j].Key
	})

	for _, ref := range refs {
		secret := &corev1.Secret{}
		key := types.NamespacedName{Namespace: namespace, Name: ref.Name}
		err := r.Get(ctx, key, secret)
		if err != nil {
			if apierrors.IsNotFound(err) {
				// Stable sentinel for missing secret: "__missing__:<name>:<key>"
				_, _ = fmt.Fprintf(h, "__missing__:%s:%s\n", ref.Name, ref.Key)
				continue
			}
			return "", err
		}

		val, ok := secret.Data[ref.Key]
		if !ok {
			// Stable sentinel for missing key inside an existing secret.
			_, _ = fmt.Fprintf(h, "__missing_key__:%s:%s\n", ref.Name, ref.Key)
			continue
		}

		_, _ = fmt.Fprintf(h, "%s:%s:%x\n", ref.Name, ref.Key, val)
	}

	// Hash the image env secret (all keys).
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: namespace, Name: envSecretName}
	err := r.Get(ctx, key, secret)
	if err != nil {
		if apierrors.IsNotFound(err) {
			_, _ = fmt.Fprintf(h, "__missing__:%s:*\n", envSecretName)
		} else {
			return "", err
		}
	} else {
		keys := make([]string, 0, len(secret.Data))
		for k := range secret.Data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			_, _ = fmt.Fprintf(h, "%s:%s:%x\n", envSecretName, k, secret.Data[k])
		}
	}

	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}

// computeConfigMapHash builds a stable hash of the Data map in a ConfigMap. If
// the ConfigMap does not exist, a stable sentinel value is used so that when it
// is later created the hash changes and triggers a restart. This mirrors the
// computeSecretHash behaviour for missing secrets.
func (r *AgentReconciler) computeConfigMapHash(ctx context.Context, namespace, cmName string) (string, error) {
	h := sha256.New()

	cm := &corev1.ConfigMap{}
	err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: cmName}, cm)
	if err != nil {
		if apierrors.IsNotFound(err) {
			_, _ = fmt.Fprintf(h, "__missing__:%s\n", cmName)
			return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
		}
		return "", err
	}

	// Sort keys for a deterministic hash regardless of map iteration order.
	keys := make([]string, 0, len(cm.Data))
	for k := range cm.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintf(h, "%s:%s\n", k, cm.Data[k])
	}

	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}

// effectiveSkills returns the skill ids an agent mounts. Skills are selected on
// the agent alone: the referenced image carries none, so an agent with no
// selection runs with no skills.
func effectiveSkills(agent *ainselv1alpha1.Agent) []string {
	return agent.Spec.Skills
}

// effectiveMCPServers returns the MCP server definitions the agent
// connects to: the agent's own selection when set (explicit override, empty
// = no servers), falling back to the referenced image's servers (the shared
// runtime profile's defaults). Agent definitions are snapshots resolved by
// the hub at write time, so registry edits never rewrite running agents.
func effectiveMCPServers(agent *ainselv1alpha1.Agent, img *ainselv1alpha1.AgentImage) []ainselv1alpha1.AgentImageMCPServer {
	if agent.Spec.MCP != nil {
		servers := make([]ainselv1alpha1.AgentImageMCPServer, 0, len(agent.Spec.MCP.Servers))
		for _, s := range agent.Spec.MCP.Servers {
			// The types are field-identical; staticcheck prefers the conversion.
			servers = append(servers, ainselv1alpha1.AgentImageMCPServer(s))
		}
		return servers
	}
	return img.Spec.MCPServers
}

// effectiveEnv returns the environment variables the agent pod takes from its
// runtime profile: the referenced image's Env (the shared defaults) with the
// agent's own overrides merged in by name. An agent entry matching an image
// name replaces that value; any other name is appended, so an agent can add
// variables the profile does not define. Image order is preserved and agent-only
// names keep their request order, which keeps the rendered Secret and env list
// stable across reconciles.
func effectiveEnv(agent *ainselv1alpha1.Agent, img *ainselv1alpha1.AgentImage) []ainselv1alpha1.AgentImageEnvVar {
	if len(agent.Spec.Env) == 0 {
		return img.Spec.Env
	}
	overrides := make(map[string]ainselv1alpha1.AgentEnvVar, len(agent.Spec.Env))
	order := make([]string, 0, len(agent.Spec.Env))
	for _, e := range agent.Spec.Env {
		if _, seen := overrides[e.Name]; !seen {
			order = append(order, e.Name)
		}
		// Duplicate names in the agent's list: the last entry wins. The hub
		// rejects duplicates, so this only guards hand-edited CRs.
		overrides[e.Name] = e
	}

	out := make([]ainselv1alpha1.AgentImageEnvVar, 0, len(img.Spec.Env)+len(order))
	inImage := make(map[string]bool, len(img.Spec.Env))
	for _, e := range img.Spec.Env {
		inImage[e.Name] = true
		if o, ok := overrides[e.Name]; ok {
			// The types are field-identical; staticcheck prefers the conversion.
			out = append(out, ainselv1alpha1.AgentImageEnvVar(o))
			continue
		}
		out = append(out, e)
	}
	for _, name := range order {
		if inImage[name] {
			continue
		}
		out = append(out, ainselv1alpha1.AgentImageEnvVar(overrides[name]))
	}
	return out
}

// computeSkillsHash builds a stable hash of the Data map in the shared skills
// ConfigMap. If the ConfigMap does not exist, a stable sentinel value is used
// so that when it is later created the hash changes and triggers a restart.

func (r *AgentReconciler) computeSkillsHash(ctx context.Context, namespace string) (string, error) {
	h := sha256.New()

	cm := &corev1.ConfigMap{}
	err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: sharedskills.ConfigMapName}, cm)
	if err != nil {
		if apierrors.IsNotFound(err) {
			_, _ = fmt.Fprintf(h, "__missing__:%s\n", sharedskills.ConfigMapName)
			return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
		}
		return "", err
	}

	keys := make([]string, 0, len(cm.Data))
	for k := range cm.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintf(h, "%s:%s\n", k, cm.Data[k])
	}

	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}
