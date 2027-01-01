# CRD Reference

> For the admin-facing model — how to use these CRDs to configure agents
> for your org — see the
> [administrator guide](administrator-guide.md). This document is the raw
> spec derived from `shared/api/api/v1alpha1/*.go`.
>
> **Note:** `Trigger` and `CronTrigger` were moved from Kubernetes CRDs to
> database tables.
> Their Go types still exist in `shared/api/api/v1alpha1/` as the canonical
> schema used by the hub REST API, and are documented below for schema
> completeness.

All CRDs use API group `ainsel.dev` version `v1alpha1`.

`Agent`, `AgentImage`, and `WebhookConnector` share an optional `spec.managedBy` field:
the name of the external system (e.g. `gitops`, `helm`, `plugin`) that authors the
resource. Any value other than empty or `user` makes the resource **externally
managed**: the hub REST API refuses every mutation with `409 Conflict` and the console
renders it read-only. The hub API never sets or changes it — external tooling writes it
directly into the CR. See [`api-reference.md`](api-reference.md#managed-resources-managedby).

---

## Agent

Defines an AI agent with its LLM configuration, persona, runtime settings,
and scaling parameters.

The agent operator reconciles `Agent` resources into Kubernetes Deployments.
An `Agent` references an [`AgentImage`](#agentimage) via `spec.imageRef.name`
for its container image and tool catalog.

### Spec

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `displayName` | string | Yes | Human-readable agent name |
| `description` | string | No | Agent description |
| `managedBy` | string | No | External manager name (pattern `^[a-z0-9][a-z0-9.-]{0,62}$`). Any value other than empty/`user` makes the agent read-only for the hub API (`409` on mutation) and the console, except for the plugin a `plugin-<id>` value names — a plugin-authenticated create may stamp its own `plugin-<id>` |
| `imageRef.name` | string | Yes | Name of the `AgentImage` CR in the same namespace that provides the container image and tool catalog |
| `runtime.imagePullPolicy` | string | No | Kubernetes image pull policy (`Always`, `Never`, `IfNotPresent`) |
| `runtime.resources` | ResourceRequirements | No | CPU/memory requests and limits for the agent pod |
| `llm.model` | string | Yes | LLM model identifier (e.g. `unsloth/gpt-oss-120b-GGUF:F16`) |
| `llm.provider` | string | Yes (no schema default) | LLM provider backend. Enum: `ollama-cloud`, `opencode`, `alibaba-cloud`, `openai`, `anthropic`, `google`, `custom`. Each provider is described once in the `shared/api/llmprovider` registry, which sets its Pi provider key, Pi API type, default base URL and key env var. `openai`, `anthropic` and `google` run on Pi's built-in providers: the generated `models.json` supplies only the key, the block's `baseUrl` override and per-model overrides (`llm.contextWindow` when set, `llm.vision`, `llm.cost`), so Pi's model catalog keeps each model's reasoning and API settings. `llm.temperature` applies to the OpenAI-compatible providers only (`ollama-cloud`, `opencode`, `alibaba-cloud`, `custom`). Unknown values are rejected by the API server; an unset provider fails the reconcile with `Ready=False` / reason `InvalidLLMProvider` — there is deliberately no fallback to a built-in provider, so agents never end up on a provider nobody chose |
| `llm.maxTurns` | int | No | Maximum tool-use loop turns |
| `llm.temperature` | float64 | No | LLM sampling temperature. Applied only for the OpenAI-compatible providers (`ollama-cloud`, `opencode`, `alibaba-cloud`, `custom`). The operator mirrors this into the `TemperatureApplied` status condition: `True` (reason `Applied`) when it is sent, `False` (reason `TemperatureNotSupported`) when it is set on `openai`, `anthropic` or `google`, and absent while unset. A temperature stored under an OpenAI-compatible provider stays on the spec after a switch to one of those three (the hub reads an absent value as "leave unchanged"), so the condition stays `False` until the value is cleared. The console hides the field for those three |
| `llm.maxOutputTokens` | int | No | Most tokens one model reply may use, thinking included; written as `maxTokens` to `models.json`. A reply that reaches it is cut off, so a reasoning model on a large task can spend all of it thinking and answer nothing. pi lowers it by itself when less room is left in the context window. Unset means pi's default: 16384, or the catalog value for `openai`, `anthropic` and `google`. Minimum 1024. A longer reply also takes longer: check it against the image's `TURN_TIMEOUT_MS`. Takes effect when the agent's pod next starts |
| `llm.vision` | bool | No | Whether pi sends image input. When true the operator advertises `"input": ["text", "image"]` to pi, so screenshots and image attachments are attached; while false pi sends none, even to a model that can see them. The endpoint is never probed: images sent to a model that cannot see them fail the request. Takes effect when the agent's pod next starts (the init container copies `models.json` in at start). Default false |
| `llm.thinkingLevelMap` | map[string]string | No | Translates pi's thinking levels (`off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`) into the reasoning-effort value the model accepts, written to the model's `thinkingLevelMap` in `models.json`. pi sends its level as the request's reasoning effort, and some models accept only a subset — Qwen4 rejects `medium` with a 400 — so a `custom` endpoint serving one needs e.g. `{"minimal": "low", "medium": "high"}`. A level mapped to `""` is written as `null`, pi's "unsupported". The spec's levels lay over the provider's own map (Alibaba Token Plan ships one; Pi's built-in providers take them as a model override merged over the catalog); levels left out keep that mapping or pass through. Keys outside the level list are rejected by the API server and the hub. Through the hub API an absent map keeps the stored one and `{}` clears it. Takes effect when the agent's pod next starts |
| `llm.modelLicense` | string | No | The licence the named model arrives under, as reviewed by whoever set it (e.g. `Apache-2.0`, `Qwen Community License 1.0`). The operator mirrors the value into the `ModelLicenseRecorded` status condition and reports the absence, but never verifies it — a model licence can restrict a deployment by business type while every agent keeps running, and a controller cannot judge a business model. See [Model Licensing](model-licensing.md) |
| `persona.id` | string | Yes | ULID of a persona managed by the hub. The operator mounts a ConfigMap named `persona-<id>` (rendered by the hub) at `/etc/agent/persona.md` |
| `enabledTools[]` | []string | No | **This agent's tool grant**: exact `AgentImage.spec.tools[].name` values from the referenced image's catalog (so `mcp__<server>__<tool>` for a single MCP tool), plus the server-level form `mcp__<server>` (or the bare `<server>`) for an MCP server the agent effectively has — its own `spec.mcp.servers`, or the image's `spec.mcpServers` while it pins none. The runtime enforces it — passed to the pod as `AGENT_TOOLS`, and the `ainsel-tools` pi extension withholds every tool it does not name. **Absent or empty grants nothing: the agent runs with no tools.** Names the image does not declare, and server-level names of servers the agent does not have, are rejected by the hub with `400` |
| `skills[]` | []string | No | **This agent's skill selection**: skill ids from the hub's skill library (`/skills`). Scoped to the agent, not the image — an agent gets its skills whatever image it runs on. Absent or empty = no skills (there is no image-level default to inherit). The hub renders them into the agent's skills ConfigMap; unknown ids are rejected with `400` |
| `mcp.servers[]` | []AgentMCPServer | No | Agent-scoped MCP servers (`name`, `url`, `tokenFromEnv`), resolved from the hub's MCP registry when the agent is written. Present = explicit override (`servers: []` = connect to none); absent = inherit the image's `mcpServers`. The operator injects `MCP_SERVERS` / `MCP_SERVER_TOKENS` from this list |
| `env[]` | []AgentEnvVar | No | Per-agent environment variables (`name`, `value`, `secret`) layered on top of the referenced image's `env`: a matching name overrides the image's value and secret flag, a new name is added. The operator writes the effective set to the `<agent>-image-env` Secret and injects each entry into the agent container |
| `scaling.replicas` | int32 | No | Concurrency cap: the maximum number of per-task Jobs the operator keeps in flight for this agent (default 1). Each queued task gets its own Job up to this cap; `0` stops dispatch — tasks stay queued and run when the cap goes back up |
| `scaling.disabled` | bool | No | Set by the operator for a stopped agent: hold at zero even if the hub still counts queued work. Cleared on start |
| `workingHours.timezone` | string | No | IANA zone the window is read in (default `UTC`), so `09:00` means 09:00 *there*. An unknown zone is rejected by the API on write; a window that cannot be read at delivery time fails **open** and the work is delivered, so a typo cannot stall a queue forever |
| `workingHours.days[]` | []int32 | No | Weekdays the window repeats on, numbered as in cron: `0` and `7` are Sunday, `1` Monday … `6` Saturday. Empty = every day |
| `workingHours.start`, `workingHours.end` | string | No / Yes | `HH:MM` wall-clock bounds. An `end` before the `start` is one window that closes the following day (`22:00`–`06:00` is a night shift); equal bounds leave no window at all and are rejected |
| `memory.enabled` | bool | Yes | Enable shared memory |
| `memory.provider` | string | No | Memory provider |
| `ollamaCloud.apiKeySecretRef` | SecretKeySelector | No | Secret containing the Ollama Cloud API key (key: `api-key`). Used when `llm.provider` is `ollama-cloud` |
| `ollamaCloud.baseUrl` | string | No | Override for the Ollama Cloud API base URL (default `https://ollama.com/v1`). Written to the generated `models.json`; the endpoint is never probed |
| `openCode.apiKeySecretRef` | SecretKeySelector | No | Secret containing the OpenCode API key (key: `api-key`). Used when `llm.provider` is `opencode` |
| `openCode.baseUrl` | string | No | Override for the OpenCode API base URL (default `https://opencode.ai/zen/go/v1`) |
| `alibabaCloud.apiKeySecretRef` | SecretKeySelector | No | Secret containing the Alibaba Token Plan API key (key: `api-key`). Used when `llm.provider` is `alibaba-cloud` |
| `alibabaCloud.baseUrl` | string | No | Override for the Alibaba base URL — e.g. a different MaaS region than the built-in `https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1`, or a private compatible-mode endpoint |
| `openAI.authMethod` | string | No | How an `openai` agent authenticates: `APIKey` (default) uses `openAI.apiKeySecretRef`; `ChatGPTSignIn` uses a ChatGPT subscription through OpenAI's official *Sign in with ChatGPT*. In sign-in mode the operator creates a ReadWriteOnce PVC `agent-<name>-pi-credentials` (size and storage class from the chart's `agentOperator.credentialVolume`) holding Pi's `auth.json`, renders no `OPENAI_API_KEY`, and each task pod checks the sign-in before it runs (see `SignInRequired` under Status). Switching back to `APIKey` deletes the PVC and the sign-in with it. With `runtime.securityHardened` (the default) the storage class must support `fsGroup`, because UID 1000 creates Pi's `auth.json.lock` directory in the volume root |
| `openAI.apiKeySecretRef` | SecretKeySelector | No | Secret containing the OpenAI API key (key: `api-key`), exposed to Pi as `OPENAI_API_KEY`. Used when `llm.provider` is `openai` and `openAI.authMethod` is `APIKey`; Pi's built-in OpenAI provider (Responses API) |
| `openAI.baseUrl` | string | No | Override for the OpenAI API base URL (default `https://api.openai.com/v1`) |
| `anthropic.apiKeySecretRef` | SecretKeySelector | No | Secret containing the Anthropic API key (key: `api-key`), exposed to Pi as `ANTHROPIC_API_KEY`. Used when `llm.provider` is `anthropic`; Pi's built-in Anthropic provider (Messages API) |
| `anthropic.baseUrl` | string | No | Override for the Anthropic API base URL (default `https://api.anthropic.com`) |
| `google.apiKeySecretRef` | SecretKeySelector | No | Secret containing the Gemini API key (key: `api-key`), exposed to Pi as `GEMINI_API_KEY`. Used when `llm.provider` is `google`; Pi's built-in Google provider (Gemini API) |
| `google.baseUrl` | string | No | Override for the Gemini API base URL (default `https://generativelanguage.googleapis.com/v1beta`) |
| `customProvider.url` | string | No | Base URL of a custom OpenAI-compatible LLM API (e.g. `https://api.openai.com/v1`). Required when `llm.provider` is `custom` (the `customProvider` block is optional, but `url` is mandatory when `customProvider` is specified) |
| `customProvider.apiKeySecretRef` | SecretKeySelector | No | Secret containing the custom provider API key (key: `api-key`). The generated `models.json` registers the custom endpoint under the Pi provider key `ainsel-custom` (before #89 it was `openai`, which shadowed Pi's built-in OpenAI provider) |

Outside its `workingHours` an agent is handed no work. The hub publishes no due-task ids
for it, and the due-task ids are the only thing the operator dispatches from — so no task
Job is created and **no container starts**. That is the point: a schedule that only
delayed the work would still be waking pods. Queued tasks drain in id order when the
window next opens, and nothing is exempt: a chat message sent at 23:00 to a
09:00–17:00 agent is answered when the window opens, not before.

`scaling.replicas: 0` is the other way to hold the queue, and it is the one a person
uses: work keeps queueing, no Job is created, and raising the cap releases the backlog in
id order. `workingHours` is the schedule the agent's people keep. The difference is the
lift: `replicas` is raised by a person, a window closes by itself. Working hours are
evaluated at read time, so no controller or timer has to be told when a window changes.

### Status

| Field | Type | Description |
|-------|------|-------------|
| `conditions` | []Condition | `Ready`, `ConsumerReady`, `Degraded`
| `replicas` | int32 | Containers running now (operator, from the Deployment) |
| `pendingTasks` | int32 | Tasks waiting for this agent — **written by the hub**, read by the operator |
| `activeTasks` | int32 | Tasks claimed and in flight — hub-written; scale-down waits for these to finish |
| `queueObservedAt` | Time | When the hub last *measured* this agent's queue — hub-written. If it goes stale the operator holds its container count instead of scaling down |
| `lastInvocation` | Time | Last queue activity (hub-written idle clock driving the quiet window). `nil` means the hub has never observed this agent, which is not the same as its queue being empty |
| `scaling` | AgentScalingStatus | The operator's decision: `desired` count, `mode` (`static` or `queue`), `reason` and `message` explaining it (`ScaledToZero`, `Draining`, `QueueSignalStale`, …) |
| `chatGPTSignIn` | AgentChatGPTSignInStatus | Only for `openAI.authMethod: ChatGPTSignIn`, written by the operator: `signedInAt` (last successful sign-in), `signInFailedAt` (a task pod last found the sign-in missing or rejected), `lastVerifiedAt` (a completed task or keep-alive check last confirmed the sign-in), `handledSession`. Absent for every other agent |
| `observedGeneration` | int64 | Last observed generation |

`SignInRequired` (only on agents with `openAI.authMethod: ChatGPTSignIn`; absent
otherwise): `True` with reason `NotSignedIn` until the first sign-in succeeds, or
`SignInExpired` once a task pod's pre-check exits `78` after the latest sign-in
(OpenAI rejected the refresh, or no credential is stored). While it is `True` the
operator dispatches no task Job; due tasks stay queued and run after the next sign-in.
`spec.scaling.replicas` is never changed. `False` with reason
`SignedIn` otherwise. A network or OpenAI outage during the pre-check is retried and
then fails the pod normally, so it never sets this condition.

The hub and the operator both write this status, and neither clobbers the other's
fields: each patches only its own (`pendingTasks`, `activeTasks`, `queueObservedAt`,
`lastInvocation` for the hub; `replicas`, `scaling`, `chatGPTSignIn`, conditions for the operator). The
split is load-bearing — the operator scales on a drain signal it does not own, so it
must not be the one to clear it.

### Example

```yaml
apiVersion: ainsel.dev/v1alpha1
kind: Agent
metadata:
  name: code-reviewer
  namespace: ainsel
spec:
  displayName: "Code Reviewer"
  description: "Reviews pull requests for code quality and correctness"
  imageRef:
    name: ainsel-ai-agent-latest
  runtime:
    imagePullPolicy: IfNotPresent
    resources:
      requests:
        cpu: 100m
        memory: 128Mi
      limits:
        cpu: 500m
        memory: 512Mi
  llm:
    model: unsloth/gpt-oss-120b-GGUF:F16
    provider: ollama-cloud
    modelLicense: Apache-2.0
    maxTurns: 25
    temperature: 0.3
  persona:
    id: 01HQTS7XKZ4P9XRN3Q8X9XKXKW
  enabledTools:
    - forgejo
    - git
    - shell
  skills:
    - git-review
  mcp:
    servers:
      - name: memory-server
        url: http://memory-server.ainsel.svc.cluster.local:8080/mcp
  env:
    # Layered on top of the referenced image's env: LOG_LEVEL overrides the
    # image's value, FEATURE_FLAGS is added.
    - name: LOG_LEVEL
      value: debug
    - name: FEATURE_FLAGS
      value: beta
  scaling:
    # At most two tasks run at once, each in its own Job; with an empty queue
    # the agent runs nothing at all — there is no standing container.
    replicas: 2
  workingHours:
    # Mon-Fri, 09:00-17:00 Berlin time. Work that arrives outside the window is kept
    # and dispatched when it opens; until then no pod is started for it.
    timezone: Europe/Berlin
    days: [1, 2, 3, 4, 5]
    start: "09:00"
    end: "17:00"
  memory:
    enabled: true
    provider: example
  ollamaCloud:
    apiKeySecretRef:
      name: ollama-cloud-apikey
      key: api-key
```

---

## AgentImage

Defines a **runtime profile**: the container image an agent runs on, the
capabilities that runtime provides (its tool catalog), and the environment, MCP
servers and sidecars it needs. It deliberately holds no per-agent configuration —
tool and skill selection live on the `Agent`, so two agents on the same runtime can
use different subsets without a second image resource.
Referenced by `Agent.spec.imageRef.name`.

### Spec

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `displayName` | string | Yes | Human-readable image name |
| `description` | string | No | Image description |
| `managedBy` | string | No | External manager name (pattern `^[a-z0-9][a-z0-9.-]{0,62}$`). Any value other than empty/`user` makes the image read-only for the hub API (`409` on mutation, including MCP refresh) and the console, except for the plugin a `plugin-<id>` value names — a plugin-authenticated create may stamp its own `plugin-<id>` |
| `imageURL` | string | Yes | Container image URL (e.g. `registry.example.com/ainsel/ainsel-ai-agent:latest`) |
| `tools[]` | []AgentImageTool | No | This image's capability catalog: what the runtime provides. A list of options, not a grant — an agent is given a subset of it via `Agent.spec.enabledTools` |
| `tools[].name` | string | Yes | Tool name |
| `tools[].kind` | string | Yes | Tool kind: `container`, `shell`, or `mcp` |
| `tools[].description` | string | No | Tool description |
| `tools[].mcpSource` | string | No | MCP source identifier (for `mcp` kind tools) |
| `tools[].disabled` | bool | No | **Deprecated, ignored.** It restricted no agent on its own — the grant is `Agent.spec.enabledTools`. The hub never writes it; a stored value survives untouched so existing objects still decode. Dropped with the next schema tightening |
| `tools[].isNew` | bool | No | True if added by last refresh; cleared on next PUT |
| `tools[].examples[]` | []AgentImageToolExample | No | Usage examples for the tool |
| `tools[].examples[].title` | string | Yes | Example title |
| `tools[].examples[].snippet` | string | Yes | Example code snippet |
| `env[]` | []AgentImageEnvVar | No | Environment variables injected into every agent pod using this image. Operator-set vars take precedence. When `secret` is true, the hub API masks the value |
| `env[].name` | string | Yes | Environment variable name |
| `env[].value` | string | Yes | Environment variable value |
| `env[].secret` | bool | No | If true, the value is treated as sensitive and masked by the hub API |
| `mcpServers[]` | []AgentImageMCPServer | No | External MCP servers whose tools are imported into the image tool catalog via refresh |
| `mcpServers[].name` | string | Yes | MCP server name |
| `mcpServers[].url` | string | Yes | MCP server URL |
| `mcpServers[].tokenFromEnv` | string | No | Name of an agent-pod env var whose value is forwarded as the bearer token. Empty means anonymous. Must match `^[A-Z_][A-Z0-9_]*$` (max 64 chars) |
| `sidecars[]` | []AgentImageSidecar | No | Sidecar containers injected alongside the agent runtime in the same pod |
| `sidecars[].name` | string | Yes | Container name and MCP server name used in `MCP_SERVERS` |
| `sidecars[].image` | string | Yes | Container image URL |
| `sidecars[].port` | int32 | No | Container listen port (default: 8080) |
| `sidecars[].mcpPath` | string | No | When non-empty, the operator appends an `MCP_SERVERS` entry pointing to this sidecar (e.g. `/mcp`) |
| `sidecars[].env[]` | []AgentImageEnvVar | No | Environment variables for the sidecar container |

### Status

| Field | Type | Description |
|-------|------|-------------|
| `phase` | string | `Ready` |

### Example

```yaml
apiVersion: ainsel.dev/v1alpha1
kind: AgentImage
metadata:
  name: ainsel-ai-agent-latest
  namespace: ainsel
spec:
  displayName: "AInsel AI Agent (latest)"
  description: "Default agent image with forgejo, git, and shell tools"
  imageURL: registry.example.com/ainsel/ainsel-ai-agent:latest
  tools:
    - name: forgejo
      kind: container
      description: "Forgejo MCP server for issue/PR operations"
    - name: git
      kind: shell
      description: "Git operations via shell"
    - name: memory
      kind: mcp
      mcpSource: memory-server
      description: "Shared memory MCP server"
      examples:
        - title: Store a memory
          snippet: "memory_store(content=\"hello\", user_id=\"agent1\")"
  env:
    - name: LOG_LEVEL
      value: info
    - name: API_KEY
      value: secret-value
      secret: true
  mcpServers:
    - name: memory-server
      url: http://memory-mcp.ainsel.svc:8080/mcp
      tokenFromEnv: MEMORY_MCP_TOKEN
  sidecars:
    - name: sqlite-mcp
      image: registry.example.com/ainsel/sqlite-mcp:latest
      port: 9090
      mcpPath: /mcp
```

---

## WebhookConnector

Configures a webhook receiver for an external source (e.g. Forgejo, GitHub),
including the webhook endpoint, HMAC verification, and container image.

> The previous `ForgejoConnector` CRD was replaced by this generic
> `WebhookConnector`. The old fields (`url`, `externalUrl`, `credentials`,
> `events`) no longer exist.

### Spec

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `displayName` | string | No | User-facing name |
| `managedBy` | string | No | External manager name (pattern `^[a-z0-9][a-z0-9.-]{0,62}$`). Any value other than empty/`user` makes the connector read-only for the hub API (`409` on mutation, including secret rotation) and the console, except for the plugin a `plugin-<id>` value names — a plugin-authenticated create may stamp its own `plugin-<id>` |
| `webhookEndpoint` | string | Yes | URL to paste into the source webhook settings. Set by the hub when creating the connector; read-only thereafter |
| `signatureHeader` | string | Yes | HTTP header the sender puts the HMAC-SHA256 signature in (e.g. `X-Hub-Signature-256` for GitHub, `X-Forgejo-Signature` for Forgejo) |
| `deliveryHeader` | string | No | HTTP header a generic sender puts its per-delivery id in. The receiver derives the event id from it, so a redelivery that repeats the id is dropped instead of becoming a second event. `X-GitHub-Delivery`, `X-Forgejo-Delivery`, `X-Gitea-Delivery` and `X-Gogs-Delivery` are always read; without any delivery header the event id is time-based |
| `webhookSecret.secretRef.name` | string | Yes | Name of the K8s Secret holding the MAC key |
| `webhookSecret.secretRef.key` | string | Yes | Key in the Secret (key: `secret`) |
| `image.repository` | string | Yes | Container image repository |
| `image.tag` | string | Yes | Container image tag |
| `disabled` | bool | No | Scales the Deployment to zero when true |

### Status

| Field | Type | Description |
|-------|------|-------------|
| `conditions` | []Condition | `Ready`, `Disabled` |
| `observedGeneration` | int64 | Last observed generation |

### Example

```yaml
apiVersion: ainsel.dev/v1alpha1
kind: WebhookConnector
metadata:
  name: c-0c4b01e3 # the connector's generated id — set by the hub, routes events
  namespace: ainsel
spec:
  displayName: "connector-forgejo-ainsel"
  webhookEndpoint: "https://ainsel.example.com/webhooks/c-0c4b01e3"
  signatureHeader: "X-Forgejo-Signature"
  webhookSecret:
    secretRef:
      name: connector-c-0c4b01e3-webhook-hmac
      key: secret
  image:
    repository: ainsel-webhook-receiver   # prefixed with global.imageRegistry
    tag: latest
```

---

## Plugin

Registers an external plugin service the platform can route tool calls to.
A `Plugin` names an in-cluster Service running a plugin container image,
pinned by digest, and records the manifest the plugin declares together with
the permissions an operator has approved.

### Spec

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `displayName` | string | No | User-facing name |
| `service.name` | string | Yes | Name of the Kubernetes Service the plugin is reached over (in the Plugin's namespace). Must be a DNS-1123 label (max 63 chars): the reconciler interpolates it into `http://<name>.<namespace>.svc:<port>`, so a name with `.`, `#` or `/` would point the operator at an attacker-chosen host |
| `service.port` | int32 | Yes | Port the plugin listens on (1–65535) |
| `image.repository` | string | Yes | Container image repository |
| `image.digest` | string | Yes | Image digest, pinned to an exact build (`sha256:` + 64 hex chars). Required: plugins are third-party code and must not move on a mutable tag |
| `disabled` | bool | No | Stops the plugin from being routed to when true (default `false`) |
| `approvedPermissions` | []string | No | Declared permissions an operator has granted. A declared permission not listed here is not effective |
| `groupAccess` | []string | No | Group ids the plugin's background identity may act for (phase 3) |

### Status

| Field | Type | Description |
|-------|------|-------------|
| `conditions` | []Condition | `Ready`; reasons: `Ready`, `Disabled`, `SignatureRejected`, `NoVerifiedEndpoints`, `Unreachable`, `InvalidManifest`, `Incompatible`, `PermissionsPending` |
| `observedGeneration` | int64 | Last observed generation |
| `signature` | PluginSignatureStatus | Image signature verification state (omitted if not verified yet) |
| `signature.verified` | bool | Whether the plugin image signature was successfully verified |
| `signature.signer` | string | Identity that signed the image (from the signing certificate or keyless identity) |
| `signature.digest` | string | Image digest that was verified |
| `signature.policyHash` | string | Hash of the signing policy used for verification |
| `signature.checkedAt` | Time | When the signature was last verified |
| `signature.message` | string | Last verification error, if any |
| `verifiedEndpoints` | []string | Sorted list of "ip:port" endpoints verified to be running the exact image digest specified in `spec.image.digest` |
| `manifest` | object | Validated manifest JSON as the raw document (unknown fields are preserved) |
| `declaredPermissions` | []string | Permissions the manifest asks for, approved or not |
| `version` | string | Plugin version reported by the manifest |

### Example

```yaml
apiVersion: ainsel.dev/v1alpha1
kind: Plugin
metadata:
  name: example-plugin
  namespace: ainsel
spec:
  displayName: "Example Plugin"
  service:
    name: example-plugin
    port: 8080
  image:
    repository: ghcr.io/acme/example-plugin
    digest: sha256:0000000000000000000000000000000000000000000000000000000000000000
  approvedPermissions:
    - agents:read
```

---

## Trigger

> **DB-backed (not a Kubernetes CRD).** `Trigger` was moved from a CRD to a
> database table. The Go type in
> `shared/api/api/v1alpha1/trigger_types.go` remains the canonical schema used
> by the hub REST API. It is documented here for schema completeness.

Routes events from a connector to an agent, with optional filters.

### Spec

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `displayName` | string | Yes | User-facing trigger name |
| `agentRef` | string | Yes | **Id** of the agent that should receive matching events (the `a-…` name of its `Agent` CR) — display names are not valid refs |
| `connectorRef` | string | Yes | **Id** of the connector that sources events (the `c-…` name of its `WebhookConnector` CR) — display names are not valid refs |
| `filters[]` | []Filter | No | Event filters to apply before delivering to the agent |

#### Filter

Each filter has three fields:

| Field | Type | Description |
|-------|------|-------------|
| `field` | string | Dot-separated path into the event payload (e.g. `repo`, `action`, `issue.labels.name`). A path that crosses an array collects the value from every element, so `issue.labels.name` is the list of label names |
| `op` | string | Comparison operator (see table below) |
| `value` | string | Comparison value (used by all operators except `in`/`not-in`) |
| `values` | []string | Comparison values for `in` and `not-in` operators |

**Supported operators:**

| Operator | Description |
|----------|-------------|
| `eq` | Exact string match |
| `neq` | Not equal |
| `contains` | Field contains the value as a substring |
| `not-contains` | Field does not contain the value |
| `prefix` | Field starts with the value |
| `suffix` | Field ends with the value |
| `in` | Field value is one of the entries in `values` |
| `not-in` | Field value is not in `values` |
| `regex` | Field matches the value as a regular expression |

Operators are canonicalized before matching (case-insensitive, inner spaces
collapsed): the aliases `contains not` and `not in` are accepted and treated as
`not-contains` and `not-in`. Validation happens on the hub REST API only: there,
unknown operators are rejected with `400` on create/update, as is an empty
`values` list for `in`/`not-in`. A Trigger applied as a CR does not go through
that check — an unknown operator there simply never matches, silently
disabling the filter.

`regex` matches with Go's RE2 engine: unanchored (substring semantics, like
`contains`) and case-sensitive. An invalid pattern never matches — it fails
silently, with no validation error.

Filters are combined with AND logic — all filters must match for the trigger to fire.

### Status

| Field | Type | Description |
|-------|------|-------------|
| `conditions` | []Condition | `AgentRefValid`, `ConnectorRefValid` |
| `observedGeneration` | int64 | Last observed generation |

### Example

```yaml
# DB-backed schema (not a Kubernetes CRD). Shown as YASL for illustration.
displayName: "Code Review on PR Open"
agentRef: a-3f9a2b
connectorRef: c-1a2b3c
filters:
  - field: type
    op: eq
    value: pull_request
```

---

## CronTrigger

> **DB-backed (not a Kubernetes CRD).** `CronTrigger` was moved from a CRD to
> a database table. The Go type in
> `shared/api/api/v1alpha1/crontrigger_types.go` remains the canonical schema
> used by the hub REST API. It is documented here for schema completeness.

Schedules a recurring prompt delivered to an agent on a cron schedule.
Unlike a webhook-driven `Trigger`, a `CronTrigger` has no connector — the
hub emits a synthetic event on the schedule (connector `cron`) and enqueues
the task directly for the trigger's agent.

### Spec

| Field | Type | Required | Description |
|--------|------|----------|-------------|
| `displayName` | string | Yes | User-facing cron trigger name |
| `agentRef` | string | Yes | Name of the Agent that should receive the scheduled prompt |
| `schedule` | string | Yes | Standard 5-field cron expression (minute hour day-of-month month day-of-week, in the hub's local time). E.g. `0 9 * * 1-5` fires at 09:00 on weekdays |
| `prompt` | string | Yes | Text delivered to the agent as the user message on each fire. Sent verbatim — no event template rendering |
| `enabled` | bool | No | Whether the schedule is active. Defaults to `true` when unset. Allows pausing without deleting |

### Status

| Field | Type | Description |
|-------|------|-------------|
| `conditions` | []Condition | `AgentRefValid`, `ScheduleValid`, `Ready` |
| `lastRun` | Time | Last time the cron trigger fired and published an event |
| `nextRun` | Time | Next scheduled fire time computed by the hub |
| `observedGeneration` | int64 | Last observed generation |

### Example

```yaml
# DB-backed schema (not a Kubernetes CRD). Shown as YAML for illustration.
displayName: "Daily Code Review Summary"
agentRef: code-reviewer
schedule: "0 9 * * 1-5"
prompt: "Summarize all open pull requests and post a daily digest."
enabled: true
```