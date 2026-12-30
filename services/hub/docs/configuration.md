# Configuration

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `HUB_DB_URL` | _required_ | Postgres DSN. The hub refuses to start without it: it is the event queue, the trigger and cron trigger store, the log and conversation store, and the source the metric panels read by default. |
| `HUB_PORT` | `8080` | Port for the REST API server |
| `HUB_METRICS_PORT` | `9090` | Port for Prometheus metrics |
| `HUB_NAMESPACE` | `ainsel` | Kubernetes namespace for CRD operations |
| `HUB_PROMETHEUS_URL` | _(unset)_ | Prometheus HTTP base URL, used for the token endpoints and raw PromQL only. Those return `503` when it is unset; the event metrics endpoints do not need it. |
| `HUB_METRICS_SOURCE` | `postgres` | Which backend answers `/metrics/summary` and `/metrics/timeseries`: `postgres` reads the hub's own records, `prometheus` reads the scraped `hub_*_total` counters. Anything else falls back to `postgres` with a warning at startup. See [observability.md](../../../docs/observability.md). |
| `HUB_AUTH_EVENT_RETENTION_DAYS` | `90` | Auth events (table `auth_events`) older than this many days are deleted by an hourly sweep. `0` disables the age-based deletion. |
| `HUB_AUTH_EVENT_MAX_ROWS` | `100000` | After the age-based sweep, `auth_events` is trimmed to this many rows (newest kept). `0` disables the row cap. |
| `HUB_TOKEN_ROLLUP_RETENTION_DAYS` | `400` | Daily token/cost rollups (table `token_rollups`) older than this many days are deleted by the hourly sweep. `0` keeps them forever. The hourly sweep folds complete UTC days into `token_rollups` before it prunes conversation rows, and skips that day's prune when the rollup itself failed, so token history outlives the raw rows (issue #417). |
| `HUB_CONVERSATION_RETENTION_DAYS` | `7` | `task_conversations` (token transcripts and subject rows) older than this many days are pruned. `0` or negative falls back to the built-in default. The token endpoints answer windows reaching past this from `token_rollups`; transcript drill-down (`/conversations`) stays bounded by it. |
| `HUB_INVOCATION_RETENTION_DAYS` | `7` | `invocations` older than this many days are pruned. `0` or negative falls back to the built-in default. Kept equal to the conversation retention by default so a run is fully readable or gone; widening only affects drill-down links, never the token aggregates. |
| `HUB_TASK_LOG_RETENTION_DAYS` | `7` | `task_logs` older than this many days are pruned. `0` or negative falls back to the built-in default. |
| `HUB_EVENT_RETENTION_DAYS` | `30` | Terminal `agent_tasks` (`completed`, `failed`, `expired`) and routed events with no remaining tasks older than this many days are pruned in 1,000-row batches, tasks before events. Open tasks and unrouted events are preserved. `0` or negative falls back to the built-in default. Chart: `hub.retention.eventDays`. |
| `HUB_DEFAULT_AGENT_IMAGE` | _(unset)_ | Container image of the built-in `AgentImage` `ainsel-standard-pi` ("AInsel Standard (Pi)"). Once the cache is in sync at startup the hub creates that image, or moves its `imageURL` to this value if the hub created it earlier (`spec.managedBy: ainsel`). An image of that name the hub does not manage is never touched. A newly created image is filed under group `legacy` and marked public. Unset disables the seeding; an existing image stays. The chart sets it from `hub.defaultAgentImage`. |

### Webhook connectors

Both variables below are read by the same connector-config loader
(`internal/api/connector_config.go`). The chart always renders both, so an
out-of-chart deployment has to set them by hand.

| Variable | Default | Description |
|----------|---------|-------------|
| `CONNECTOR_IMAGE_WEBHOOK` | _(unset)_ | Default image for webhook connectors, accepted as `repository[:tag][@digest]`. **Required for creating webhook connectors** — creating one without it fails with `CONNECTOR_IMAGE_WEBHOOK not configured`. The hub does not pull this image itself: it parses the value into a new connector's `spec.image.{repository,tag,digest}`, and the event-gateway operator composes the container reference from those fields. The chart manages it from `hub.connectorImages.webhook.{repository,tag,digest}` (always set, so the error is only reachable for non-chart deployments). |
| `PLATFORM_EXTERNAL_URL` | _(unset)_ | Externally-reachable platform base URL. The hub uses it to build the webhook delivery URL it reports for a connector — `<PLATFORM_EXTERNAL_URL>/webhooks/<connector-name>` (one trailing `/` is trimmed) — the URL operators register at the git host. The chart derives it from `hub.platformExternalUrl`, falling back to `https://<hub.ingress.host><frontend.basePath>`. |

`CONNECTOR_IMAGE_WEBHOOK` parsing rules:

- **A colon is a tag separator only when what follows is not a path.** In
  `zot.platform.svc:5000/ainsel/receiver` the colon is a registry port and the
  reference has *no* tag. The **last** colon is the candidate, so a tagged image
  in a port-bearing registry keeps its tag.
- **A digest is kept separately from the tag.** A tag is a moving pointer the
  receiver follows (rebuild + push → the next connector rollout picks it up);
  a digest is a demand that nothing moves. When both are set, the digest pins
  the build and the tag merely records which tag that build came from.
- **No tag and no digest ⇒ `latest` is applied**, matching container-runtime
  default behaviour — the least-pinned configuration.

### Plugins, internal secrets & misc

| Variable | Default | Description |
|----------|---------|-------------|
| `HUB_SELF_URL` | _(unset)_ | The hub's own in-cluster address. Turns on the plugin registry sync loop (30s interval), which registers a plugin's agent MCP endpoint as a registry row agents can attach; unset, the loop logs that it is disabled and stays off. The chart always sets it. See [writing-a-plugin.md](../../../docs/writing-a-plugin.md). |
| `HUB_AGENT_MCP_ENABLED` | `false` | Turns on the platform's read-only MCP plane for agents: `POST /api/internal/agent-mcp` serves the platform's own state (agents, invocations, logs, token usage, metrics, channels, the MCP registry, the skill catalogue) to agent runtimes, and the hub registers itself in the registry as the `ainsel` row (`managedBy: hub`) so agent images attach it. One flag gates both halves — a row pointing at an endpoint that answers 503 reads to an agent as a broken platform. Needs `HUB_SELF_URL` for the row and `HUB_INTERNAL_VALIDATE_SECRET` for auth. Every mounted tool is a read; see [administrator-guide.md](../../../docs/administrator-guide.md). Chart: `hub.agentMCP.enabled`. |
| `HUB_WS_ALLOWED_ORIGINS` | _(empty)_ | Comma-separated extra Origins allowed to open `/api/v1/ws`. Same-origin is always permitted, so this is only needed when the UI is served from a different host or port than the hub API (local development). |
| `HUB_RATE_LIMIT_RPS` | `30` | Sustained per-IP request rate for the API. See [api-reference.md](../../../docs/api-reference.md). |
| `HUB_RATE_LIMIT_BURST` | `60` | Per-IP burst allowance on top of `HUB_RATE_LIMIT_RPS`; invalid or non-positive values keep the default. |
| `HUB_ALLOW_INSECURE_NO_AUTH` | `false` | Dev-only bypass that lets the API start without auth middleware when the configured auth mode leaves it unconfigured — the hub logs a loud startup banner when this is active. Never enable on a reachable host; the chart exposes it as `auth.allowInsecureNoAuth`. See the Auth sections above and [access-control.md](../../../docs/access-control.md). |
| `HUB_PLUGIN_CREDENTIAL_SECRET` | _(unset)_ | Signing secret for short-lived plugin credentials; unset (or too short) disables them. Details in [access-control.md](../../../docs/access-control.md). |
| `HUB_SKILLS_MCP_TOKEN` | _(unset)_ | Dedicated bearer token for the read-only skill catalogue MCP (`/api/internal/skills/mcp`, in-cluster). Unset leaves the endpoint answering `503` — configured-off, never open. Deliberately separate from `HUB_INTERNAL_VALIDATE_SECRET`. Details in [api-reference.md](../../../docs/api-reference.md). |
| `HUB_INTERNAL_VALIDATE_SECRET` | _(unset)_ | Bearer secret for the internal user-token validate endpoint; unset disables it. The cluster-wide internal credential — keep it out of agent-visible env. Details in [administrator-guide.md](../../../docs/administrator-guide.md). |

### Auth-event audit trail

The hub persists auth events (`auth_login`, `auth_login_failed`,
`auth_password_changed`, `user_created`, `user_password_reset`,
`user_deleted`) in Postgres and serves them from the admin-only
`GET /api/v1/audit/auth-events` endpoint — see
[api-reference.md](../../../docs/api-reference.md#audit). Both retention limits are applied by one hourly
sweep (age-based delete first, then the row cap) and are **not** related to
`scripts/hub-retention.py`, which prunes Docker Hub image tags. The chart
exposes them as `hub.authEvents.retentionDays` and `hub.authEvents.maxRows`.

### Auth (OIDC)

The chart renders the base auth vars (`HUB_AUTH_MODE`, `OIDC_ISSUER`,
`OIDC_AUDIENCE`, `OIDC_SIGNING_ALGS`, `OIDC_ROLES_CLAIM`, …) from `auth.*` values — see
[deployment.md](../../../docs/deployment.md) and the chart README. The
endpoint overrides below have **no chart values**; set them as raw hub-backend
pod env (e.g. `hub.extraEnv`):

| Variable | Default | Description |
|----------|---------|-------------|
| `OIDC_JWKS_URL` | _(unset)_ | Pin the JWKS endpoint, overriding the issuer's OIDC discovery document. Leave unset for standards-compliant IdPs. |
| `OIDC_USERINFO_URL` | _(unset)_ | Pin the userinfo endpoint, overriding discovery. Hub backend only — the frontend login flow always uses discovery. |

`OIDC_SIGNING_ALGS` is a comma-separated allowlist (default `RS256`):
`RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`,
`ES512`, and `EdDSA` are supported; `HS*`, `none`, and unknown values fail
startup. Tokens must be JWT access tokens; opaque-token introspection is
not supported. Discovery must report the exact configured issuer, and
userinfo must match the validated token's `sub` before claims are used.

`OIDC_ROLES_CLAIM` defaults to `groups`; installations configured through the
legacy `ZITADEL_ISSUER` or `OIDC_PROJECT_ID` variables keep
`urn:zitadel:iam:org:project:roles`. Configure a nested path such as
`realm_access.roles` where your provider nests roles; exact claim keys take precedence
over dotted paths. Roles are informational: hub database records determine
permissions. `ZITADEL_ISSUER` and `OIDC_PROJECT_ID` remain aliases; neutral
variables take precedence, and an unset audience falls back to the legacy
project ID before the client ID.

### Auth (local)

With `HUB_AUTH_MODE=local` — or `oidc+local`, where it is the break-glass path
alongside the IdP — the hub authenticates users against its own `users` table
(argon2id password hashes) and issues stateless session JWTs.
See the [API Reference](../../../docs/api-reference.md#local-authentication) for the
login/password endpoints and for how password changes invalidate issued sessions.

| Variable | Default | Description |
|----------|---------|-------------|
| `HUB_LOCAL_JWT_SECRET` | _required_ | HS256 signing secret for local session JWTs. The hub refuses to start in local mode without it. Rotating it invalidates every session; it is not covered by token versioning — treat it like a credential. |
| `HUB_LOCAL_ADMIN_USER` | `admin` | Username of the admin account bootstrapped on first start. |
| `HUB_LOCAL_ADMIN_PASSWORD` | _(unset)_ | Password for the bootstrap admin. Used only while that account does not exist; ignored afterwards (change it via `PUT /api/v1/auth/password`). |

The password policy for these accounts is configurable via the variables
below. The chart renders them from `auth.local.passwordPolicy.*`; invalid
values fail startup naming the offending variable. Unset variables keep the
historical defaults, and the maximum length stays hard-coded at 128 (DoS
guard, not a policy knob).

| Variable | Default | Description |
|----------|---------|-------------|
| `HUB_LOCAL_PASSWORD_MIN_LENGTH` | `8` | Minimum password length (1–128). Enforced on user create, admin password reset, and self-service password change; violations return a `400` listing every broken rule. Also checked against `HUB_LOCAL_ADMIN_PASSWORD` when the bootstrap admin is created. |
| `HUB_LOCAL_PASSWORD_CHARACTER_CLASSES` | _(unset)_ | Comma-separated required character classes: `lower`, `upper`, `digit`, `symbol` (ASCII printable non-alphanumeric). Empty means no class requirement. Unknown names fail startup. |

The effective policy is served at `GET /api/v1/auth/password-policy`
(authenticated) so the console can render matching hints on all password
forms. Password expiry (`maxAgeDays`) is not implemented yet — it needs the
forced-password-change flow first.

## Helm Values

When deployed via the ainsel-chart:

```yaml
hub:
  image:
    repository: registry.example.com/ainsel/ainsel-hub-backend
    tag: latest
  port: 8080
  metricsPort: 9090
  namespace: ainsel
  ingress:
    enabled: true
    host: ainsel.example.com
    path: /ainsel/api
    className: nginx
  resources:
    requests:
      cpu: 50m
      memory: 128Mi
    limits:
      cpu: 200m
      memory: 256Mi
  authEvents:
    retentionDays: 90
    maxRows: 100000
  retention:
    eventDays: 30
```

## Kubernetes RBAC

The hub backend needs read access to:
- `Agent` CRDs (for API and trigger resolution)
- `WebhookConnector` CRDs (for API)

And write access for API mutations (create, update, delete). Triggers and
cron triggers are stored in Postgres, not as CRDs.

The one-time [`migrate-triggers`](../cmd/migrate-triggers/main.go) tool (see
[Upgrading from CRD-based trigger storage](../../../docs/upgrade-guide.md#migrating-triggers-from-crd-storage))
additionally needs read access to `Trigger` and `CronTrigger` CRDs in
`HUB_NAMESPACE` when run in-cluster.

`hub migrate-skills-shape` (see
[Migrating the skills wrapper to a list](../../../docs/upgrade-guide.md#migrating-the-skills-wrapper-to-a-list))
needs `get`/`list`/`patch` on `ainsel.dev/agents` in the namespace it migrates —
which the `hub` ServiceAccount already has, so the chart's hook Job needs no
extra grants. It reads `spec.skills` as unstructured JSON, so it works on objects the
hub itself cannot decode; it needs no database access at all.
