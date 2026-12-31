# Configuration Reference

## Full values.yaml Reference

> Defaults in this reference mirror `chart/values.yaml`; when in doubt,
> `values.yaml` wins. Every nested key also carries a comment in
> `values.yaml` — this page is the complete key reference, other docs link
> here instead of duplicating tables.

### Global

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `namespace` | string | `ainsel` | Kubernetes namespace for all resources |
| `global.imageRegistry` | string | `ghcr.io/ainsel-project` | Registry prefix for every **project** image. Each `*.image.repository` is a bare name and this is prepended to it, so one line moves the whole install to a mirror, a fork's namespace, or your own registry. Set `""` to render the repository as written (what the pre-namespace `dpinsel/ainsel-*` images need). A repository whose first path segment is a hostname — contains `.` or `:`, or is `localhost` — is already a full reference and is used verbatim. Never applied to the bundled PostgreSQL image, which keeps Docker Hub. Composed by the `ainsel.image` helper in `templates/_helpers.tpl`; `scripts/test-chart-image-namespace.py` asserts it |
| `createNamespace` | bool | `false` | Render the `Namespace` object inside the chart. Leave `false` (recommended) and use `helm install --create-namespace` or a pre-created namespace: rendering it inside the chart makes fresh installs fail ownership validation on Helm 3.x when the namespace already exists |

### NetworkPolicy

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `networkPolicy.enabled` | bool | `true` | Apply a default-deny-ingress policy plus per-component allow rules. Requires a network stack that enforces NetworkPolicy (Calico, Cilium, k3s' built-in controller; plain flannel on upstream Kubernetes does **not** enforce) |
| `networkPolicy.ingressNamespace` | string | `ingress-nginx` | Namespace running the ingress controller that serves the hub UI. Required so browser API traffic (ingress → hub) is allowed under the default-deny policy |
| `networkPolicy.allowAcmeSolver` | bool | `true` | Allow ingress-controller traffic to reach cert-manager HTTP-01 solver pods. Without it, ACME http01 issuance fails under default-deny (`wrong status code 502`). Disable only if you issue certificates via DNS-01 or provide pre-existing secrets |
| `networkPolicy.connectorWebhookSources` | list | `[]` | Additional sources allowed to deliver webhooks to connector receiver pods, as a list of NetworkPolicy `from` peer objects. Use this when a webhook producer runs inside the cluster and delivers to connectors directly instead of through the ingress controller |
| `networkPolicy.dnsServerNamespace` | string | `kube-system` | Namespace running the cluster DNS servers. The `agent-egress` and `egress-proxy` policies scope their port-53 egress to the DNS pods there, closing the DNS-tunneling exfil path an open "port 53 anywhere" rule leaves. Set this if CoreDNS runs in another namespace — otherwise agent pods cannot resolve anything |
| `networkPolicy.dnsPodSelector` | map | `{k8s-app: kube-dns}` | The pod labels the scoped port-53 rules match inside `dnsServerNamespace`. The namespace alone would let an agent reach any pod in it on 53, so the rule needs a pod label too — and `k8s-app: kube-dns` is the upstream CoreDNS label, not a universal one: OpenShift labels its DNS pods `dns=default`. Set this to what your DNS pods carry, or the scoped rules refuse name resolution for the pods they protect; `{}` allows every pod in the namespace on 53 |

### Agent Egress

Without the proxy, `agent-egress` gives agent pods open 443/TCP egress (LLM
APIs, forge, package registries) — the only guard against a prompt-injected
agent exfiltrating through it is the model behaving. `agentEgress.proxy.enabled`
replaces the open rule with a domain allow-list enforced by an in-cluster Squid
forward proxy (issue #356). See
[docs/network-policies.md](../../docs/network-policies.md#domain-filtered-https-egress-agentegressproxy)
for the enforcement model, the fail-closed behaviour, and the list of tools
known to ignore `HTTPS_PROXY` (verify your agent runtime honors the proxy before
enabling — Node's built-in `fetch` does not).

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `agentEgress.proxy.enabled` | bool | `false` | Replace the open 443/TCP agent egress rule with the allow-listing Squid proxy. Off by default so existing installs render byte-identical. When on, tools that ignore `HTTP(S)_PROXY` fail closed (intended) |
| `agentEgress.proxy.image` | object | `ubuntu/squid:6.13-25.04_beta` | Proxy image. Set `image.digest` to pin the build you validated |
| `agentEgress.proxy.port` | int | `3128` | Proxy port (rendered into squid config, Service, and the NetworkPolicies) |
| `agentEgress.proxy.allowedDomains` | list | `[]` | Free-form allow-list. Squid dstdomain semantics: an entry matches that domain **and every subdomain of it**, with or without a leading dot (`"example.com"` and `example.com` both allow `api.example.com`; only whether the bare apex itself must appear differs). This config offers no exact-match form, so an entry is never narrower than the domain you write — adding `api.openai.com` also allows `anything.api.openai.com`. Enabling the proxy with an empty merged list fails the render (it would deny every agent HTTPS request) |
| `agentEgress.proxy.presets` | list | `[]` | Named domain sets switched on by name, rendered from the chart's preset map (`ainsel.egressPresets` in `_helpers.tpl`): `github`, `npm`, `goproxy`, `pypi`, `crates`. Unknown names fail the render |
| `agentEgress.proxy.noProxy` | list | `[]` | Extra destinations that bypass the proxy (joined into `NO_PROXY`; comma-separated entries allowed). The hub service, the namespace's svc domains, the cluster DNS suffix and the proxy itself are always included. `NO_PROXY` alone does not open a path — direct traffic also needs an `extraEgress` rule |
| `agentEgress.proxy.extraEgress` | list | `[]` | Extra agent egress peers, as `{to: [<NetworkPolicy peer>], ports: [...]}` objects (mirrors `networkPolicy.connectorWebhookSources`). Use for in-cluster HTTPS LLM endpoints reached via `noProxy` — with the proxy on there is no open 443 rule anymore |
| `agentEgress.proxy.resources` | object | 50m/64Mi → 200m/256Mi | Proxy resources (small tier; single replica — the proxy is not an HA promise in this first cut) |

### Resource Sizing Tiers

The default resource values in `values.yaml` are the **small** tier (single-node
dev cluster). Overlay files are provided for larger deployments:

| Overlay | Target | Usage (released chart; `<X.Y.Z>` = chart version, no `v`) |
|---|---|---|
| `values.yaml` (defaults) | 1–2 users, dev | `helm upgrade --install ainsel oci://ghcr.io/ainsel-project/charts/ainsel --version <X.Y.Z> -n ainsel --create-namespace` |
| `values-medium.yaml` | ~10 active agents | fetch `chart/values-medium.yaml` from tag `v<X.Y.Z>` (raw URL or checkout), then the same command with `-f values-medium.yaml` |
| `values-large.yaml` | ~100 active agents | same, with `-f values-large.yaml` |

Per-component resource requests/limits by tier (CPU/memory):

| Component | Small (default) | Medium (~10 agents) | Large (~100 agents) |
|---|---|---|---|
| agentOperator | 50m/64Mi → 200m/256Mi | 100m/128Mi → 400m/512Mi | 300m/512Mi → 1/2Gi |
| eventGatewayOperator | 50m/64Mi → 200m/256Mi | 100m/128Mi → 400m/512Mi | 300m/512Mi → 1/2Gi |
| hub | 50m/128Mi → 200m/256Mi | 200m/512Mi → 500m/1Gi | 500m/1Gi → 2/4Gi |
| frontend | 10m/16Mi → 100m/64Mi | 50m/64Mi → 100m/128Mi | 100m/128Mi → 200m/256Mi |
| postgres | 50m/256Mi → 500m/512Mi | 200m/512Mi → 1/2Gi | 500m/1Gi → 2/4Gi |
| mcp | 50m/64Mi → 200m/128Mi | 100m/128Mi → 400m/256Mi | 300m/256Mi → 1/1Gi |

Medium and large values are **estimates** — not yet load-tested. Measure under
your actual workload and adjust accordingly. StatefulSet storage sizes
(`postgres.storage`) are orthogonal to
CPU/memory tiers; scale them independently.

### Common scheduling & security overrides

Every component block (`agentOperator`, `eventGatewayOperator`, `hub`, `frontend`,
`postgres`, `mcp`) accepts the same tail of standard Kubernetes overrides,
written `<component>.<key>`:

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `<component>.resources` | object | per component (see tiers) | CPU/memory requests and limits |
| `<component>.nodeSelector` | object | `{}` | Node selector |
| `<component>.tolerations` | list | `[]` | Tolerations |
| `<component>.affinity` | object | `{}` | Affinity rules |
| `<component>.podAnnotations` | object | `{}` | Extra pod annotations |
| `<component>.podLabels` | object | `{}` | Extra pod labels |
| `<component>.podSecurityContext` | object | see `values.yaml` | Pod-level securityContext (`runAsNonRoot`, seccomp `RuntimeDefault`; empty for `frontend`/`postgres`) |
| `<component>.securityContext` | object | see `values.yaml` | Container-level securityContext (runAsUser 65532, no privilege escalation, drop all capabilities; empty for `frontend`/`postgres`) |
| `<component>.imagePullSecrets` | list | `[]` | Pull secrets for the component's images |
| `<component>.priorityClassName` | string | `""` | PriorityClass for the pods |
| `<component>.extraEnv` | list | `[]` | Extra container env entries (`{name, value}` or `{name, valueFrom}`) |
| `<component>.extraVolumes` | list | `[]` | Extra pod volumes |
| `<component>.extraVolumeMounts` | list | `[]` | Extra mounts on the main container |
| `<component>.serviceAccount.annotations` | object | `{}` | Annotations on the rendered ServiceAccount. **Only exists on `agentOperator`, `eventGatewayOperator`, `hub`, and `mcp`** — `frontend` and `postgres` do not render a ServiceAccount |

### Agent Operator

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `agentOperator.enabled` | bool | `true` | Set to `false` to skip deploying the agent operator entirely |
| `agentOperator.replicas` | int | `1` | Operator replicas |
| `agentOperator.image.repository` | string | `ainsel-k8s-ai-agent-operator` | Image repository, prefixed with `global.imageRegistry` |
| `agentOperator.image.tag` | string | `""` | Image tag; empty follows the chart's `appVersion` |
| `agentOperator.image.pullPolicy` | string | `IfNotPresent` | Image pull policy |
| `agentOperator.agentGracePeriod` | string | `0` (flag omitted) | Grace period for the terminating signal sent to agent pods, passed as `--agent-grace-period`. Parsed as a Go duration, so it needs a unit: `"30m"`, not `"1800"` |
| `agentOperator.insecureRegistries` | list | `[]` (flag omitted) | Registry hosts (exact `host:port`) whose image digests are resolved over plain HTTP, passed as `--insecure-registries`. For development registries; every other registry is HTTPS only |
| `agentOperator.resources` | object | 50m/64Mi → 200m/256Mi | CPU/memory |

### Event Gateway Operator

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `eventGatewayOperator.enabled` | bool | `true` | Set to `false` to skip deploying the event gateway operator entirely |
| `eventGatewayOperator.replicas` | int | `1` | Operator replicas |
| `eventGatewayOperator.clusterWideRbac` | bool | `true` | Install a ClusterRole + ClusterRoleBinding. Required by the released operator images, which watch Deployments, Services, Ingresses etc. across all namespaces. With cluster-wide watching, only **one** event gateway operator may run per cluster; set to `false` once you run an operator image that honors `POD_NAMESPACE` scoping |
| `eventGatewayOperator.hubURL` | string | `""` | Passed as `HUB_URL` to the operator, which injects it into webhook-receiver connector pods. Defaults to the chart's hub service name when empty |
| `eventGatewayOperator.image.repository` | string | `ainsel-k8s-event-source-gateway-operator` | Image repository, prefixed with `global.imageRegistry` |
| `eventGatewayOperator.image.tag` | string | `""` | Image tag; empty follows the chart's `appVersion` |
| `eventGatewayOperator.image.pullPolicy` | string | `IfNotPresent` | Image pull policy for the operator container |
| `eventGatewayOperator.connectorImagePullPolicy` | string | `IfNotPresent` | Pull policy applied to the webhook-receiver connector pods the operator creates (**not** the operator container above). Use `Always` for mutable tags (e.g. `:dev`) so newly built images are picked up on rollout |
| `eventGatewayOperator.resources` | object | 50m/64Mi → 200m/256Mi | CPU/memory |

### Plugin Signing

Rendered into the `<release>-plugin-signing` ConfigMap, mounted read-only at
`/etc/ainsel/plugin-signing/` in the event gateway operator and read there by
`--plugin-signing-policy`. The operator reads it at startup, so a change rolls
the operator pod (the pod template carries a checksum of the ConfigMap).

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `plugins.requireSignature` | bool | `true` | Require every plugin image to carry a signature that verifies against the trust material below. With `false`, a signature that is present must still verify, but an unsigned plugin is accepted |
| `plugins.signing.keys` | list | `[]` | PEM-encoded public keys (cosign `--key` form). RSA keys below 2048 bits are rejected when the policy loads |
| `plugins.signing.keyless` | list | `[]` | Sigstore identities: `issuer` plus **exactly one** of `subject` (exact) or `subjectRegExp` (Go regexp, must be anchored with `^` and `$`) |
| `plugins.signing.trustedRootFile` | string | `""` | In-cluster path to a sigstore `trusted_root.json`, for installs that cannot reach the public TUF mirror. Empty means public good — mount the file yourself via `eventGatewayOperator.extraVolumes` and point here |
| `plugins.signing.registryAuthSecrets` | list | `[]` | Names of docker-server Secrets in the release namespace the operator reads registry credentials from when verifying signatures (rendered as `PLUGIN_REGISTRY_AUTH_SECRETS`). Needed for plugin images in private registries, e.g. the `ghcr-pull` secret a plugin pod pulls through. Empty verifies anonymously. Secrets are read and parsed once at startup; restart the operator after rotating or replacing them. A missing, wrongly typed, or malformed Secret prevents the operator from starting rather than silently falling back to anonymous verification |

A file the operator cannot parse or validate (unknown key, bad PEM, a keyless
entry with both `subject` and `subjectRegExp`) is a startup error, and the
operator then runs with a policy that requires a signature and trusts nothing —
never with "signing is off". See the administrator guide's plugin signing
section for worked examples.

### Hub

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `hub.replicas` | int | `1` | Hub backend replicas |
| `hub.image.repository` | string | `ainsel-hub-backend` | Image repository, prefixed with `global.imageRegistry` |
| `hub.image.tag` | string | `""` | Image tag; empty follows the chart's `appVersion` |
| `hub.image.pullPolicy` | string | `IfNotPresent` | Image pull policy |
| `hub.port` | int | `8080` | API server port |
| `hub.metricsPort` | int | `9090` | Metrics port |
| `hub.agentMCP.enabled` | bool | `false` | Opt in to the platform's read-only MCP plane for agents. On, the hub serves `POST /api/internal/agent-mcp` (agents read token usage, invocation history, logs, metrics, channels, the MCP registry and the skill catalogue) and registers itself in the MCP registry as the `ainsel` server, so agent images attach it the way they attach a plugin's. Off, the endpoint answers 503 and no row is written — a row for an endpoint that refuses callers reads to an agent as a broken platform. Every tool on it is a read, so it needs no self-modification guard. See the [agent MCP section of the administrator guide](../../docs/administrator-guide.md#plugins). |
| `hub.namespace` | string | `""` | Namespace the hub backend operates on (agents, backfill, ownership). Defaults to the top-level `namespace` when empty. Only set this if the hub must operate on a different namespace than it is deployed to |
| `hub.ingress.enabled` | bool | `true` | Enable ingress |
| `hub.ingress.host` | string | `ainsel.example.com` | Ingress hostname |
| `hub.ingress.path` | string | `/ainsel/api` | Ingress path prefix; only `<path>/v1/*` is published |
| `hub.ingress.className` | string | `nginx` | Ingress class. `nginx` renders regex paths and nginx rewrite annotations; any other class renders a literal `<path>/v1` Prefix path (no nginx annotations) — configure controller-side rewrite middleware |
| `hub.ingress.tlsSecretName` | string | `hub-tls` | Secret holding the TLS certificate for this host |
| `hub.ingress.annotations` | object | `nginx.ingress.kubernetes.io/rewrite-target: /api/$2` | Ingress annotations |
| `hub.platformExternalUrl` | string | `""` | Externally-reachable platform URL. When empty it is derived from the hub ingress host and `frontend.basePath` (`https://<hub.ingress.host><basePath>`) |
| `hub.connectorImages.webhook.repository` | string | `ainsel-webhook-receiver` | Webhook-receiver image repository, prefixed with `global.imageRegistry`. Rendered into the hub's `CONNECTOR_IMAGE_WEBHOOK` (`repository:tag[@digest]`); the hub copies repository/tag/digest into a new connector's `spec.image.*`, the event-gateway operator composes the container image from them. Parsing rules in [services/hub/docs/configuration.md](../../services/hub/docs/configuration.md#webhook-connectors) |
| `hub.connectorImages.webhook.tag` | string | `""` | The tag the receiver follows: rebuild the image and this tag moves, and the next rollout of the connector picks it up (empty follows the chart\'s `appVersion`) |
| `hub.connectorImages.webhook.digest` | string | `""` | Set to pin the receiver to one build — then the tag records where that build came from and nothing moves it |
| `hub.defaultAgentImage.enabled` | bool | `true` | Have the hub write the built-in "AInsel Standard (Pi)" `AgentImage` (`ainsel-standard-pi`) on every start, so the first agent needs no image registration. `false` stops the writes; an image already created stays until you delete it |
| `hub.defaultAgentImage.repository` | string | `ainsel-pi` | Pi runtime image repository, prefixed with `global.imageRegistry`. Rendered into the hub's `HUB_DEFAULT_AGENT_IMAGE` (`repository:tag[@digest]`) |
| `hub.defaultAgentImage.tag` | string | `""` | Empty follows the chart's `appVersion`, the Pi image the release pipeline publishes with this chart, so a `helm upgrade` upgrades the default image. Set only to pin a build |
| `hub.defaultAgentImage.digest` | string | `""` | Optional digest pin |
| `hub.resources` | object | 50m/128Mi → 200m/256Mi | CPU/memory |
| `hub.retention.eventDays` | int | `30` | Age in days after which terminal event-queue tasks and routed events with no remaining tasks are pruned in bounded batches. Rendered as `HUB_EVENT_RETENTION_DAYS`; open tasks and unrouted events are preserved. A non-positive value falls back to the 30-day default. |

> **Security note:** the hub ingress intentionally publishes only
> `<hub.ingress.path>/v1/*`. The hub also serves `/api/internal/*` (agent task
> ack/nack, event ingest, task logs, user-token validation), which authenticate
> with the cluster-wide `X-Internal-Token` shared secret and must stay
> unreachable from outside the cluster. `/health` is likewise in-cluster only —
> the pod liveness/readiness probes call it directly. See
> `chart/templates/hub/ingress.yaml` before widening the path regex.

#### Hub Environment Variables

These environment variables are read by the hub backend at startup. Pass them
via `hub.extraEnv` in your `values.yaml`. This table is not exhaustive: the hub
binary's full env-var reference — including the chart-managed variables
(`CONNECTOR_IMAGE_WEBHOOK`, `PLATFORM_EXTERNAL_URL`, `HUB_SELF_URL`, …) — is
[services/hub/docs/configuration.md](../../services/hub/docs/configuration.md#environment-variables).

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `TASK_START_TIMEOUT_SECONDS` | int | `900` | How long a task may sit unstarted (no worker activity yet) before the console flags it `queued · stuck`. Display only — nothing is retried or failed. |
| `TASK_EXPIRY_SECONDS` | int | `86400` | Pickup deadline for queued tasks, in seconds. A task still `pending` past its deadline becomes terminal `expired` — distinct from `failed` — and the sender is notified through the same path that reports a failed task (the invocation closes as `timeout`). The deadline is stamped at enqueue time, so changing this never retroactively expires existing tasks. `0` disables the reaper. |
| `HUB_EVENT_RETENTION_DAYS` | int | `30` | Age in days after which terminal queue tasks and routed, childless events are pruned in bounded batches. Chart value: `hub.retention.eventDays`. |
| `HUB_WS_ALLOWED_ORIGINS` | string | _empty_ | Comma-separated list of extra Origins allowed to open `/api/v1/ws`. Same-origin requests are always allowed, so this is only needed when the UI is served from a different host or port than the hub API (local development). Entries may be full origins (`https://app.example.com`) or bare hosts (`localhost:5173`). |
| `OIDC_JWKS_URL` / `OIDC_USERINFO_URL` | string | _empty_ | Optional escape hatches pinning the JWKS / userinfo endpoints instead of the issuer's discovery document. The chart has no dedicated values for these; see [docs/deployment.md](../../docs/deployment.md). |

### Frontend

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `frontend.enabled` | bool | `true` | Enable/disable UI deployment |
| `frontend.basePath` | string | `/ainsel` | Base path the frontend is served under (must match the ingress path prefix). Empty string serves from the domain root |
| `frontend.image.repository` | string | `ainsel-hub-frontend` | Image repository, prefixed with `global.imageRegistry` |
| `frontend.image.tag` | string | `""` | Image tag; empty follows the chart's `appVersion` |
| `frontend.image.pullPolicy` | string | `IfNotPresent` | Image pull policy |
| `frontend.ingress.enabled` | bool | `true` | Enable ingress |
| `frontend.ingress.host` | string | `ainsel.example.com` | Ingress hostname |
| `frontend.ingress.path` | string | `/ainsel(/|$)(.*)` | Ingress path (regex form used with the rewrite-target annotation) |
| `frontend.ingress.className` | string | `nginx` | Ingress class. Non-nginx classes render a literal Prefix path (trailing nginx capture groups stripped, no nginx annotations) |
| `frontend.ingress.tlsSecretName` | string | `ui-tls` | Secret holding the TLS certificate for this host |
| `frontend.ingress.annotations` | object | `nginx.ingress.kubernetes.io/rewrite-target: /$2` | Ingress annotations |
| `frontend.resources` | object | 10m/16Mi → 100m/64Mi | CPU/memory |

### Postgres

In-cluster PostgreSQL (event queue + relational store). Can be disabled in
favor of an externally managed database by pointing the hub's `HUB_DB_URL`
(via `hub.extraEnv`) elsewhere and setting `postgres.enabled: false`.

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `postgres.enabled` | bool | `true` | Deploy the in-cluster Postgres StatefulSet |
| `postgres.image.repository` | string | `postgres` | Image repository |
| `postgres.image.tag` | string | `"17-alpine"` | Image tag |
| `postgres.image.pullPolicy` | string | `IfNotPresent` | Image pull policy |
| `postgres.storage` | string | `5Gi` | PVC size for the StatefulSet |
| `postgres.storageClassName` | string | `""` | StorageClass for the data volume. Empty uses the cluster default; an existing install keeps the class its StatefulSet was created with (volume claim templates are immutable). Argo CD and other renderers without cluster access cannot detect it: installs created before this value existed must set `local-path` |
| `postgres.database` | string | `ainselhub` | Database name (used when the chart manages credentials) |
| `postgres.username` | string | `ainselhub` | Role name (used when the chart manages credentials) |
| `postgres.auth.existingSecret` | string | `""` | Name of an existing Secret to use instead of chart-generated credentials. When empty, the chart generates a random password and creates a Secret named `ainsel-hub-db`. The Secret must have keys `username`, `password`, `database`, and `dsn` (the full DSN consumed by the hub backend as `HUB_DB_URL`) |
| `postgres.resources` | object | 50m/256Mi → 500m/512Mi | CPU/memory |

### MCP Server

The AInsel MCP server ([`services/mcp`](../../services/mcp/)), opt-in.

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `mcp.enabled` | bool | `false` | Enable the AInsel MCP server |
| `mcp.image.repository` | string | `ainsel-mcp` | Image repository, prefixed with `global.imageRegistry` |
| `mcp.image.tag` | string | `""` | Image tag; empty follows the chart's `appVersion` |
| `mcp.image.pullPolicy` | string | `IfNotPresent` | Image pull policy |
| `mcp.replicas` | int | `1` | MCP server replicas |
| `mcp.port` | int | `8080` | MCP server port |
| `mcp.externalUrl` | string | `""` | Public MCP URL; sets `MCP_RESOURCE_URL` on the MCP server — see [MCP discovery](#mcp-discovery) |
| `mcp.ingress.enabled` | bool | `true` | Enable ingress (also renders the OAuth metadata well-known ingresses) |
| `mcp.ingress.host` | string | `ainsel.example.com` | Ingress hostname |
| `mcp.ingress.path` | string | `/ainsel/mcp` | Ingress path |
| `mcp.ingress.className` | string | `nginx` | Ingress class. Non-nginx classes render literal paths (no nginx rewrite annotations) — configure controller-side rewrite middleware |
| `mcp.ingress.annotations` | object | `{}` | Ingress annotations |
| `mcp.resources` | object | 50m/64Mi → 200m/128Mi | CPU/memory |

### Chat MCP Sidecar

Injected into every agent pod by the agent operator when **both** `repository`
and `tag` are configured (passed to the operator as `CHAT_MCP_IMAGE`). When
either is unset, no sidecar is added.

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `chatMCP.image.repository` | string | `ainsel-chat-mcp` | Sidecar image repository, prefixed with `global.imageRegistry` |
| `chatMCP.image.tag` | string | `""` | Sidecar image tag; empty follows the chart's `appVersion` |

### MCP discovery

`mcp.externalUrl` (empty by default) enables RFC 9728 discovery for the public
MCP endpoint. The chart passes it to the MCP server as the `MCP_RESOURCE_URL`
environment variable; when empty, the variable is unset and no discovery
metadata is advertised. Expose
`/.well-known/oauth-protected-resource<resource-path>` through your ingress.
Metadata points at the configured OIDC provider; client registration is
handled there.

### Auth

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `auth.mode` | string | `""` | Authentication mode: `oidc` (external OIDC provider — requires `oidcIssuer`/`oidcClientId`), `local` (hub-managed username/password accounts, admin bootstrapped from a chart Secret — see `auth.local`), `oidc+local` (coexistence: the login page offers both SSO and a local username/password form — requires the full OIDC config **and** the `auth.local` secrets; the local admin is bootstrapped too, so delete it via the admin users API if you want SSO-only users), `none` (no authentication; only safe port-forwarded or behind an edge auth proxy such as Authelia/Authentik/oauth2-proxy). Empty keeps the legacy behavior: OIDC when `oidcIssuer` is configured, otherwise the chart's local-mode detection auto-enables no-auth when nothing is exposed via ingress. `oidc+local` is never derived — it must be requested explicitly |
| `auth.oidcIssuer` | string | `""` | OIDC issuer URL |
| `auth.oidcClientId` | string | `""` | OIDC client id |
| `auth.oidcAudience` | string | `""` | Expected JWT audience; defaults to legacy project ID, then client ID |
| `auth.oidcSigningAlgs` | string | `"RS256"` | Comma-separated JWT signing algorithm allowlist: RS256/384/512, PS256/384/512, ES256/384/512, EdDSA. Symmetric algorithms and `none` fail startup |
| `auth.oidcScopes` | string | `""` | Space-separated scopes; standard default `openid profile email offline_access`, or explicit legacy project scope |
| `auth.oidcRolesClaim` | string | `""` | JWT role/group claim: exact key first, then dotted nested path (e.g. `realm_access.roles`). Empty reads the top-level `groups` claim, or `urn:zitadel:iam:org:project:roles` when `oidcProjectId` is set. Informational; hub DB manages permissions |
| `auth.oidcProjectId` | string | `""` | Optional legacy Zitadel project audience/scope compatibility |
| `auth.allowInsecureNoAuth` | bool | `false` | Run the hub backend **without** auth middleware (`HUB_ALLOW_INSECURE_NO_AUTH=true`). Only effective when `oidcIssuer` is empty. For local/air-gapped testing ONLY: every `/api/v1/*` endpoint becomes open to any caller. Never enable on a reachable host without an external auth proxy in front of the ingress. You normally do not need to set this by hand: when no ingress is enabled anywhere (hub/frontend/mcp) and no OIDC issuer is set, the chart detects "local mode" and enables it automatically (see `values-quickstart.yaml`) |
| `auth.internalValidateSecret` | string | `""` (deprecated) | Shared secret between hub and the MCP service protecting the `/api/internal/user-tokens/validate` endpoint. With a non-empty literal and no ref, the chart creates Secret `ainsel-internal-validate` with key `secret` and all four consumers use `secretKeyRef`. When both are unset, user-token auth is disabled and OIDC remains the only MCP auth |
| `auth.internalValidateSecretRef` | object | `{}` | Existing Secret for the internal credential. Both `name` and `key` are required, and the Secret must be in the release namespace. A set ref takes precedence over the deprecated literal and prevents the chart from creating its own Secret; an empty object leaves the default behavior unchanged |
| `auth.requireAgentTokens` | bool | `false` | Every agent has its own hub token, minted by the agent-operator into the Agent-owned Secret `agent-<name>-hub-token`; the hub reads the calling agent from it. `true` makes the agent-facing internal routes (tasks, task logs and messages, the chat sidecar, the agent MCP endpoints) refuse the shared internal secret. Leave `false` while any agent runs an image whose runner predates agent tokens. See [Agent tokens](../../docs/security-hardening.md#agent-tokens) |
| `auth.skillsMcpToken` | string | `""` | Bearer token for the read-only skill catalogue MCP (`/api/internal/skills/mcp`, in-cluster). Agents get it as a normal secret env entry on their AgentImage and reference it from `spec.mcpServers[].tokenFromEnv`. Deliberately separate from `internalValidateSecret`: that one is the cluster-wide internal credential and must not become a bearer token for a second endpoint. Unset leaves the catalogue endpoint answering 503 — opt-in per instance |
| `auth.local.adminUser` | string | `admin` | Username of the bootstrapped admin account (created on first start, `mode: local` and `mode: oidc+local`) |
| `auth.local.adminPasswordSecret` | string | `""` | Existing Secret holding the admin password under key `password`. When empty, the chart generates one into Secret `ainsel-local-admin` (read it with `kubectl -n <ns> get secret ainsel-local-admin -o jsonpath='{.data.password}' \| base64 -d`) |
| `auth.local.jwtSecretSecret` | string | `""` | Existing Secret holding the JWT signing key under key `secret`. When empty, the chart generates one into Secret `ainsel-local-jwt` |
| `auth.local.passwordPolicy.minLength` | int | `8` | Minimum local-account password length (1–128). Enforced by the hub on user create, admin password reset, and self-service password change. The maximum stays hard-coded at 128 (DoS guard, not a policy knob). Rendered as `HUB_LOCAL_PASSWORD_MIN_LENGTH` |
| `auth.local.passwordPolicy.requireCharacterClasses` | list | `[]` | Required character classes: any of `lower`, `upper`, `digit`, `symbol` (ASCII printable non-alphanumeric). Empty means no class requirement. The console reads the effective policy from `GET /api/v1/auth/password-policy` and shows matching hints. Warning: the chart-generated admin password is alphanumeric only — with `symbol` required, set `auth.local.adminPasswordSecret` to a Secret whose password contains a symbol, or the hub refuses to start when it bootstraps the admin. Rendered as `HUB_LOCAL_PASSWORD_CHARACTER_CLASSES` |

### Observability

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `observability.prometheus.url` | string | `""` | External Prometheus URL for the hub's token endpoints and raw PromQL. Leave empty to keep the hub off Prometheus entirely: event KPIs and throughput charts are still served from the hub's own database; only the token panels and raw PromQL go dark (they have no fallback) |
| `observability.metricsSource` | string | `"postgres"` | Backend answering the event KPI and timeseries panels: `postgres` (the hub's own records — written by the same routing decision that increments the counters, survive hub pod restarts) or `prometheus` (scraped `hub_*_total` counters, which still cover activity older than the hub's database retention). Changes only what the hub reads back — it still exports `/metrics` either way |
| `observability.serviceMonitor.enabled` | bool | `false` | Create ServiceMonitor resources |
| `observability.serviceMonitor.labels` | object | `{}` | Extra labels on the ServiceMonitors |
| `observability.serviceMonitor.interval` | string | `30s` | Scrape interval |
| `observability.podMonitor.enabled` | bool | `false` | Create PodMonitor resources |
| `observability.podMonitor.labels` | object | `{}` | Extra labels on the PodMonitors |
| `observability.podMonitor.interval` | string | `30s` | Scrape interval |
| `observability.prometheusRules.enabled` | bool | `false` | Install CPU throttling / OOM PrometheusRule (requires the Prometheus Operator / `monitoring.coreos.com/v1` PrometheusRule CRD) |

### Migrations

One-time shape fixes that run against existing objects after a CRD change. Each is
a Job, not a long-lived component, and each is idempotent — a run over a cluster
that needs nothing reports everything skipped and writes nothing.

| Value | Type | Default | Description |
|-------|------|---------|-------------|
| `migrations.skillsShape.enabled` | bool | `true` | Run `hub migrate-skills-shape` as a `post-install,post-upgrade` hook Job, rewriting `Agent.spec.skills` from the removed `{items: […]}` wrapper to the plain list. Post-hooks are the required ordering: the rewrite must run after this chart applies the new CRDs, because the API server rejects writing a list while the old object schema is in place. Set `false` to run it yourself (`kubectl exec deploy/hub -n <ns> -- /hub migrate-skills-shape -n <ns>`). A failing Job fails the upgrade on purpose — an unrecognized `spec.skills` shape is reported and left untouched. See [the upgrade guide](../../docs/upgrade-guide.md#migrating-the-skills-wrapper-to-a-list) |
| `migrations.skillsShape.extraArgs` | list | `[]` | Extra args for the command, e.g. `["--dry-run"]` to report without writing, or `["--all-namespaces"]` for a multi-namespace install |
| `migrations.skillsShape.resources` | object | `{}` | CPU/memory for the Job container |
| `migrations.skillsShape.nodeSelector` | object | `{}` | Node selection for the Job pod |
| `migrations.skillsShape.tolerations` | list | `[]` | Tolerations for the Job pod |
| `migrations.llmProvider.enabled` | bool | `true` | Run `hub migrate-llm-provider` as a `post-install,post-upgrade` hook Job, setting `Agent.spec.llm.provider` to `ollama-cloud` where it is empty — the provider v0.2.0 ran those agents with. The operator refuses an agent without a provider, so without it they stop on upgrade. Set `false` to run it yourself (`kubectl exec deploy/hub -n <ns> -- /hub migrate-llm-provider -n <ns>`) |
| `migrations.llmProvider.extraArgs` | list | `[]` | Extra args for the command, e.g. `["--dry-run"]` or `["--all-namespaces"]` |
| `migrations.llmProvider.resources` | object | `{}` | CPU/memory for the Job container |
| `migrations.llmProvider.nodeSelector` | object | `{}` | Node selection for the Job pod |
| `migrations.llmProvider.tolerations` | list | `[]` | Tolerations for the Job pod |
| `migrations.enabledTools.enabled` | bool | `true` | Run `hub migrate-enabled-tools` as a `pre-upgrade` hook Job, writing each Agent's current effective tool set into `Agent.spec.enabledTools` where it is empty. Empty means "no tools" from this release (the runtime denies everything an unset `AGENT_TOOLS` names), so agents that never had a grant have to be given one before they restart — which is why this one runs before the upgrade, not after. Set `false` to run it yourself (`kubectl exec deploy/hub -n <ns> -- /hub migrate-enabled-tools -n <ns>`) and grant the tools by hand. A failing Job fails the upgrade on purpose: an agent left with an empty grant comes up with no tools. See [the upgrade guide](../../docs/upgrade-guide.md#granting-tools-explicitly-empty-enabledtools) |
| `migrations.enabledTools.extraArgs` | list | `[]` | Extra args for the command, e.g. `["--all-namespaces"]` for a multi-namespace install. Not `["--dry-run"]`: on this `pre-upgrade` hook it writes nothing while the upgrade still proceeds, so every agent left without a grant comes up with no tools — dry-run it with the `kubectl exec` command above instead |
| `migrations.enabledTools.resources` | object | `{}` | CPU/memory for the Job container |
| `migrations.enabledTools.nodeSelector` | object | `{}` | Node selection for the Job pod |
| `migrations.enabledTools.tolerations` | list | `[]` | Tolerations for the Job pod |

The Job runs as the hub's own `hub` ServiceAccount, which already has
`get`/`list`/`patch` on `ainsel.dev/agents` — no extra RBAC — and uses the
`hub.image` image, so there is no second image to pin.
