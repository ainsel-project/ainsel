# Deployment Guide

## Prerequisites

- Kubernetes cluster (tested on k3s)
- Helm 3 (≥ 3.8 to install the chart from its OCI reference)
- Container registry accessible from the cluster (Zot, Docker Hub, etc.)
- Forgejo instance
- kubectl with cluster access

**PostgreSQL:** The chart bundles a PostgreSQL instance by default (`postgres.enabled: true` in `values.yaml`) — it backs the event queue, triggers, chat sessions, and all other hub state. The bundled Postgres is for evaluation and small installs. For production, use an external, operator-run Postgres (CloudNativePG or a managed service) and configure backups there; the chart does not back up either database. The hub connects using the `HUB_DB_URL` secret (`ainsel-hub-db`). To use an external server, set `postgres.enabled: false` and provide your own secret with a `dsn` key (`postgres.auth.existingSecret`).

## Step 1: Building Images

You only need this section if you are installing from a source checkout (see
*From a source checkout (development)* under Step 4). Released images are
published by CI — installing the released chart pulls them, it builds nothing.

Images for every Ainsel component are built and pushed by CI on every merge
to `main` and on every release tag. See the CI build workflows for the build
configuration.

For local development against an out-of-cluster registry, build a single
component using the Makefile in its folder. Operator folders ship
`docker-build` / `docker-push` targets, for example:

```bash
make -C operators/agent docker-build docker-push IMG=<registry>/ainsel/agent-operator:dev
```

Other components keep their build commands per folder; check the relevant
`Makefile` or `Dockerfile` for the exact target.

## Generating Required Secrets

Before running `helm install`, generate the secrets that the chart expects.

### Webhook HMAC secret

The connector uses an HMAC secret to verify that webhook payloads originate from Forgejo. Generate a random value and store it as a Kubernetes secret:

```bash
kubectl create secret generic connector-webhook-secret \
  --from-literal=secret=$(openssl rand -hex 32) \
  -n <namespace>
```

Reference this secret name in your connector configuration or `values.yaml` as appropriate.

### Postgres secret (external database only)

By default the chart provisions its own Postgres instance and auto-generates a password. If you want to use an external database, set `postgres.enabled: false` and supply an existing secret:

```bash
kubectl create secret generic ainsel-hub-db \
  --from-literal=username=<db-user> \
  --from-literal=password=<db-password> \
  --from-literal=database=<db-name> \
  --from-literal=dsn=postgres://<db-user>:<db-password>@<host>:5432/<db-name> \
  -n <namespace>
```

Then set `postgres.auth.existingSecret: ainsel-hub-db` in your `values.yaml`.

### Image pull secret (private registry)

If your images are hosted in a private registry that requires authentication, create a pull secret and add it to the default service account (or reference it in your `values.yaml`):

```bash
kubectl create secret docker-registry regcred \
  --docker-server=<registry-host> \
  --docker-username=<username> \
  --docker-password=<password> \
  -n <namespace>
```

---

## Step 2: Create Secrets

```bash
kubectl create namespace ainsel

# Forgejo admin API token (for webhook registration and agent accounts)
kubectl create secret generic forgejo-admin-token -n ainsel \
  --from-literal=token=<your-forgejo-admin-api-token>

# Webhook HMAC secret (shared between Forgejo and the connector)
kubectl create secret generic forgejo-webhook-hmac -n ainsel \
  --from-literal=secret=<your-webhook-hmac-secret>

# LLM API key (for agent runtime pods — Ollama Cloud via pi).
# The operator looks for a secret named <agent-name>-ollama-key with key "api-key".
kubectl create secret generic code-reviewer-ollama-key -n ainsel \
  --from-literal=api-key=<your-ollama-cloud-api-key>
```

## Step 3: Configure values.yaml

The Helm chart lives at [`chart/`](../chart/) in this monorepo. Create a `values.yaml` with your settings:

```yaml
namespace: ainsel

# Default, shown for clarity. Every project image below is this prefix plus the
# component's own repository name, so one line moves the whole install - a
# mirror, a fork's namespace, or your own registry.
# global:
#   imageRegistry: ghcr.io/ainsel-project

agentOperator:
  image:
    repository: ainsel-k8s-ai-agent-operator
    tag: latest

eventGatewayOperator:
  image:
    repository: ainsel-k8s-event-source-gateway-operator
    tag: latest

hub:
  image:
    repository: ainsel-hub-backend
    tag: latest
  ingress:
    enabled: true
    host: your-domain.com
    path: /ainsel/api

frontend:
  enabled: true
  image:
    repository: ainsel-hub-frontend
    tag: latest
  ingress:
    enabled: true
    host: your-domain.com
    path: /ainsel
```

`image.repository` is a name, not a full reference: `global.imageRegistry` is
prepended to it. Set `global.imageRegistry: ""` to get the bare name back, which is
what the pre-namespace images on Docker Hub need — `repository: dpinsel/ainsel-hub-backend`
with `global.imageRegistry: ""` renders exactly what it used to. A repository whose
first path segment is a hostname (`registry.example.com/team/ainsel-hub-backend`) is
already a full reference and is used verbatim, registry or not.

> **The database:** the hub stores everything in PostgreSQL — events, task
> deliveries, triggers, cron triggers, channels. `postgres.enabled` (default
> `true`) brings up the bundled single-pod StatefulSet; point the hub at your
> own server through its database secret instead (`host`, `port`, `user`,
> `password`, `dbname`, or a single `dsn`). The platform has no NATS
> dependency — the event queue lives in that same Postgres instance.

> **Note:** Connectors, agents, triggers, and personas are created at runtime via the hub UI or REST API (`/api/v1/connectors`, `/api/v1/agents`, `/api/v1/triggers`, `/api/v1/personas`). The chart does not bootstrap them.

## Authentication

`auth.mode` in `values.yaml` selects how the platform authenticates users:

| mode    | Hub                        | Frontend              | Use when |
|---------|----------------------------|-----------------------|----------|
| _(empty)_ | OIDC if `oidcIssuer` is set, otherwise no-auth (only auto-enabled when nothing is exposed via ingress) | derived | upgrading existing installs |
| `oidc`  | external OIDC provider     | IdP redirect flow     | organization SSO |
| `local` | hub-managed username/password accounts | login form | exposed installs without an IdP |
| `oidc+local` | OIDC **and** local accounts, chained: local session JWTs are verified by the hub, everything else by the IdP | login chooser (SSO button + username/password form) | gradual SSO migration, or a break-glass local admin next to SSO |
| `none`  | no auth middleware         | "no auth" indicator   | port-forward or behind an edge auth proxy (Authelia/Authentik/oauth2-proxy) |

Without any configuration the hub backend **refuses to start** unless it
gets either OIDC settings or an explicit no-auth opt-in — there is no
silent open-API default.

### OIDC (organization SSO)

```yaml
auth:
  mode: oidc
  oidcIssuer: "https://your-oidc-provider.example.com"
  oidcClientId: "ainsel"
  # Defaults to the client ID; set when the provider issues another aud claim.
  oidcAudience: "ainsel"
  oidcSigningAlgs: "RS256"
  oidcScopes: "openid profile email offline_access"
  # Optional, informational role/group claim; does not grant hub permissions.
  oidcRolesClaim: "groups"
```

OIDC providers must expose discovery (`/.well-known/openid-configuration`)
and issue signed JWT **access tokens** with the configured audience and
algorithm. Opaque access tokens and token introspection are not supported.
The frontend reads the issuer, client ID and scopes from the chart-rendered
`runtime-config.js` and uses them to drive the login flow.

Where supported, configure a separate API audience and set `oidcAudience`
to it. AInsel validates signature, issuer, audience, expiry and subject;
it cannot universally distinguish an ID token from an access token with
the same audience. OIDC has no provider-independent access-token type
claim. Clients must send the access token, not the ID token.

Register a **public** authorization-code client with PKCE (S256); the SPA
cannot keep a client secret. Register `https://<host><basePath>/auth/callback`
as the redirect URI and `https://<host><basePath>/` for logout. Preserve the
issuer exactly as discovery reports it, including its trailing slash: a
discovery issuer mismatch fails startup. Userinfo responses must have the
same `sub` as the validated JWT before their identity claims are used.

`auth.oidcSigningAlgs` is a comma-separated allowlist, defaulting to `RS256`.
Supported algorithms are `RS256`, `RS384`, `RS512`, `PS256`, `PS384`,
`PS512`, `ES256`, `ES384`, `ES512`, and `EdDSA`. Select only the algorithms
your provider uses. Empty lists or entries, `HS*`, `none`, and unknown
algorithms fail startup.

For **Authentik**, use the per-provider issuer shown in discovery, typically
`https://<authentik-host>/application/o/<application-slug>/`, and a public
client. Select an asymmetric signing key, leave token encryption disabled,
and include the `offline_access` scope mapping when refresh tokens are
wanted. Set `oidcRolesClaim: groups` if your scope mapping emits a groups
array in the access token. See the [Authentik OAuth2 provider guide](https://docs.goauthentik.io/add-secure-apps/providers/oauth2/).

`auth.oidcProjectId` is an optional legacy Zitadel compatibility setting. It
supplies the audience and project scope only when explicitly set; other
providers need no project ID. Configure **Zitadel** to issue JWT access
tokens; its project ID remains the audience when both legacy project and
client IDs are configured. The default scopes then include
`urn:zitadel:iam:org:project:id:<project-id>:aud`. An explicit `oidcAudience`
or `oidcScopes` overrides the corresponding default.
`OIDC_ISSUER` / `OIDC_AUDIENCE` are the common
service environment variables. Existing `ZITADEL_ISSUER` / `OIDC_PROJECT_ID`
remain aliases, with the neutral variables taking precedence.

JWT roles default to the top-level `groups` claim, or to the legacy
`urn:zitadel:iam:org:project:roles` claim when `auth.oidcProjectId` is set.
Use `auth.oidcRolesClaim` for another claim, such as the nested path
`realm_access.roles`. An exact claim key takes precedence over dotted
path traversal, so namespaced keys containing dots remain usable. Role
arrays contain strings; role objects use their keys as role names. Roles
are informational.
Administration and resource permissions remain explicit records in the hub
DB; an IdP group alone does not grant admin access.

These deployment contracts (fail-closed runtime config, MCP discovery and
challenge, chart env wiring) are covered by
`python3 scripts/test-oidc-deployment.py`.

#### Pinning the JWKS / userinfo endpoints

The hub backend resolves the JWKS and userinfo endpoints from the issuer's
discovery document at startup. Two optional, hub-only escape hatches
pin them explicitly:

```yaml
hub:
  extraEnv:
    - name: OIDC_JWKS_URL
      value: "https://your-oidc-provider.example.com/custom/keys"
    - name: OIDC_USERINFO_URL
      value: "https://your-oidc-provider.example.com/custom/userinfo"
```

- Each variable overrides the corresponding endpoint from the discovery
  document. Leave both unset for standards-compliant providers — that is the
  recommended setup.
- The chart has no dedicated values for these; pass them via `hub.extraEnv`
  (raw pod env) as above.
- They affect the hub backend's token validation and user enrichment only.
  The frontend login flow always uses the issuer's standard discovery and
  never reads these variables.
- They pin endpoints; they do not bypass discovery. If the discovery document
  itself is unreachable at startup, the hub fails startup even when both are
  set.

### Local users (no IdP required)

```yaml
auth:
  mode: local
  local:
    adminUser: admin   # optional, defaults to admin
```

On first start the hub bootstraps an admin account. The chart generates the
password and the JWT signing key into Secrets (stable across upgrades):

```bash
kubectl -n ainsel get secret ainsel-local-admin \
  -o jsonpath='{.data.password}' | base64 -d
```

That password was generated, not chosen, so the account is flagged and the first
login lands on a change-password screen instead of the console (see
[Access Control](access-control.md#forced-password-change)). The Secret keeps the
original value; it is not updated when the password is changed.

To bring your own credentials point `auth.local.adminPasswordSecret`
(key `password`) and `auth.local.jwtSecretSecret` (key `secret`) at
existing Secrets instead. A brought-own password forces the same first-login
change: the hub cannot tell a chart-generated password from an operator-chosen
one, and the account owner is not the one who set it. Further users are managed
via the UI (**Admin → Users**) or the `/api/v1/users` API; each is flagged the
same way when an admin sets their password. Every user can change their own
password under Profile. See `chart/values-local.yaml` for a full
example.

### OIDC + local coexistence

```yaml
auth:
  mode: oidc+local
  oidcIssuer: "https://your-oidc-provider.example.com"
  oidcClientId: "ainsel"
  local:
    adminUser: admin   # optional, defaults to admin
```

Both halves are required: the OIDC settings exactly as for `mode: oidc`,
plus the local admin/JWT Secrets as for `mode: local` (auto-generated when
not supplied). The login page offers the SSO button and the
username/password form side by side; a local session JWT is verified by the
hub and never reaches the IdP middleware, and a failed local token is
rejected as a local failure — it never surfaces as a confusing OIDC error.
Local users carry the `local:` subject prefix, so the two identity
namespaces are disjoint and each user sees only what the authz grants give
them.

Note that this mode **bootstraps the local admin** (chart-generated
password) and permanently exposes `/api/v1/auth/login` next to SSO — that
is the break-glass path. Delete the admin account via **Admin → Users** if
you want SSO-only identities despite the coexistence mode. MCP does not
accept local session JWTs by design; local users reach it via user tokens
(`/api/v1/user-tokens`) as in `local` mode.

### No auth (local or proxied installs)

For port-forward access use `chart/values-quickstart.yaml`, which disables
all ingresses; the chart then detects "local mode" and enables no-auth
automatically. To serve an unauthenticated instance through an ingress
behind an edge auth proxy set:

```yaml
auth:
  mode: none
```

Never use `mode: none` on a reachable host without such a proxy in front of
the ingress.

---

## Step 4: Install

Install the **released chart** from GHCR. Replace `<X.Y.Z>` with the chart
version — the same string as the release, with no `v` prefix (the git tag is
`v<X.Y.Z>`, the chart version is `<X.Y.Z>`). Find it on the
[releases page](https://github.com/ainsel-project/ainsel/releases); the
current release is `0.3.0`. Pinning `--version` is what makes the install
reproducible: an unpinned install from a `main` checkout asks the registry
for image tags no release has published (see
[Upgrade Guide](upgrade-guide.md)).

```bash
helm upgrade --install ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
  --version <X.Y.Z> -n ainsel --create-namespace -f values.yaml
```

The pull is anonymous — no `gh auth login` or `helm registry login` is
needed. The same command installs and upgrades, so an operator builds one
habit.

If you have no `values.yaml` yet, start from the chart defaults:

```bash
helm show values oci://ghcr.io/ainsel-project/charts/ainsel --version <X.Y.Z> > values.yaml
```

Or fetch one of the shipped overlays by raw URL — note the `v` prefix on the
tag here, where the chart version has none; mixing them up is a silent 404:

```bash
curl -fsSL -o values.yaml \
  https://raw.githubusercontent.com/ainsel-project/ainsel/v<X.Y.Z>/chart/values-quickstart.yaml
```

No registry access? The release page also attaches the packaged chart
(`ainsel-<X.Y.Z>.tgz`) to every GitHub Release — a released artifact, unlike
a checkout:

```bash
gh release download v<X.Y.Z> -p 'ainsel-*.tgz'
helm upgrade --install ainsel ./ainsel-<X.Y.Z>.tgz -n ainsel --create-namespace -f values.yaml
```

The chart does not create the namespace itself by default (`createNamespace:
false`), so either pre-create it as in Step 2 or install with
`--create-namespace` instead — as in the commands above.

### From a source checkout (development)

Only for contributors and development work: installing `./chart` from a
checkout installs whatever `main` currently holds, including unreleased
changes — and an unpinned `image.tag` then follows `appVersion`, which may
not correspond to any published image set.

```bash
helm install ainsel ./chart -n ainsel --create-namespace -f values.yaml
```

## Step 5: Create a WebhookConnector and Configure the Forgejo Webhook

Create a connector via the hub UI (Settings → Connectors → New) or the REST API. Once saved, the connector operator provisions an Ingress whose path is shown in the connector detail view.

Point Forgejo at that URL:

1. Go to Forgejo Site Administration > Webhooks (or per-org webhooks)
2. Add webhook:
   - **URL**: The webhook endpoint shown in the hub UI connector detail
   - **Secret**: The HMAC secret you configured on the connector
   - **Content Type**: `application/json`
   - **Events**: Select issues, pull requests, push, etc.

## Step 6: Verify

```bash
# Check all pods are running
kubectl get pods -n ainsel

# Check CRDs are registered (no resources expected on a fresh install — create them via UI)
kubectl get agentimages,webhookconnectors -n ainsel

# Test the API (requires a bearer token)
curl -H "Authorization: Bearer $TOKEN" https://your-domain.com/ainsel/api/v1/agents

# The /health endpoint is in-cluster only (used by the pod probes); the ingress
# publishes /api/v1/* and nothing else.
kubectl run curl-test -n ainsel --rm -it --image=curlimages/curl --restart=Never -- \
  curl -s http://hub:8080/health
```

## Backup and restore

Backups are the database and cluster operator's job; AInsel does not provide a
backup tool. The bundled Postgres PVC's `helm.sh/resource-policy: keep`
annotation prevents deletion on `helm uninstall`, but it is not a backup.

A complete backup includes:

- **Postgres:** agents' history, triggers, personas, skills, users, tokens, and
  plugin tables. Use `pg_dump`/`pg_dumpall`, CloudNativePG, or your managed
  Postgres provider's backup tooling.
- **Kubernetes resources:** `Agent`, `AgentImage`, `WebhookConnector`, and
  `Plugin` custom resources and their Secrets. Keep this state in GitOps or
  back it up with Velero; include the Secrets needed by plugins and other
  workloads.
- **Plugin-owned databases and plugin-local data:** back these up with the
  plugins' own tooling as well.

Restore in this order, with writers paused:

1. Install compatible CRDs and other prerequisites. Restore the Postgres
   database first, then each plugin-owned database.
2. Restore the custom resources and their Secrets from GitOps or Velero. Make
   sure referenced Secrets exist before starting workloads that use them.
3. Start AInsel and the plugin workloads. Verify database connectivity,
   restored history, triggers, personas, skills, users, tokens, plugin tables,
   custom resources, and plugin connections.

## Ingress controllers

The chart's ingress templates render differently depending on the
`className` set on `hub.ingress`, `frontend.ingress`, and `mcp.ingress`:

- **ingress-nginx** (`className: nginx`, the default): paths are rendered as
  nginx regexes with `nginx.ingress.kubernetes.io/use-regex` and
  `rewrite-target` annotations, which map the external paths onto the paths
  the services serve internally (this is the behaviour the chart was
  originally written for).
- **Any other class** (Traefik, HAProxy, a cloud LB controller, …): paths are
  rendered as literal paths — `pathType: Prefix` for the hub, frontend, and
  MCP ingresses, `Exact` for the MCP OAuth `.well-known` ingresses — and
  **all** `nginx.ingress.kubernetes.io/*` annotations are dropped, including
  any you set in `*.ingress.annotations`, because other controllers cannot
  interpret them.

Because the nginx rewrite annotations are not rendered on other
controllers, you must configure path rewriting in your own controller so
the services receive the paths they serve (example paths for Traefik
`ReplacePathRegex` / `StripPrefix` middleware, HAProxy rewrite rules, etc.):

| Ingress | Published path | Path the service expects |
|---|---|---|
| `hub` | `<hub.ingress.path>/v1/*` (default `/ainsel/api/v1/*`) | `/api/v1/*` |
| `frontend` | `<frontend.ingress.path>` with any trailing nginx capture groups stripped (default `/ainsel`) | the frontend serves under `frontend.basePath` |
| `ainsel-mcp` | `<mcp.ingress.path>` (default `/ainsel/mcp`) | `/mcp` |
| `ainsel-mcp-oauth-metadata` | `/.well-known/oauth-authorization-server<mcp.ingress.path>` | `/.well-known/oauth-authorization-server` |
| `ainsel-mcp-oauth-protected-resource` | `/.well-known/oauth-protected-resource<mcp.ingress.path>` | `/.well-known/oauth-protected-resource` |

> **Security:** the hub ingress must publish only
> `<hub.ingress.path>/v1/*`. The hub also serves `/api/internal/*` on the
> same port, authenticated solely by the cluster-wide `X-Internal-Token`
> secret — those routes must never be reachable from outside the cluster.
> On ingress-nginx this isolation is enforced by the regex capture group;
> on other controllers it is enforced by the literal `Prefix` path. Do not
> add rewrite or catch-all rules that widen it back to the path root.

WebhookConnector ingresses are created by the event-gateway operator with
literal `Exact` paths and are controller-agnostic already.

The rendering is covered by golden-file tests:
`python3 scripts/test-chart-ingress.py` (regenerate with `--update` after
intentional template changes).

## ArgoCD Deployment

For GitOps, create an ArgoCD Application that points at this repo's `chart/` directory:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: ainsel
  namespace: argocd
spec:
  project: default
  source:
    repoURL: https://github.com/ainsel-project/ainsel.git
    targetRevision: v<X.Y.Z>
    path: chart
    helm:
      valueFiles:
        - values.yaml
  destination:
    server: https://kubernetes.default.svc
    namespace: ainsel
  syncPolicy:
    automated:
      selfHeal: true
      prune: true
```

Pin `targetRevision` to a release tag (`v<X.Y.Z>`, note the `v` prefix) —
tracking `main` is exactly the failure mode of a moving, unreleased build.
The chart is also usable as an OCI chart source, which needs no git repo:
`repoURL: ghcr.io/ainsel-project/charts`, `path: ainsel`,
`targetRevision: <X.Y.Z>` (no `v`), with anonymous GHCR pull enabled.

## Upgrading

Upgrade to a new release with the same OCI reference, pinning the target
version:

```bash
helm upgrade ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
  --version <X.Y.Z> -n ainsel -f values.yaml
```

Before upgrading, read the [Upgrade Guide](upgrade-guide.md) for the
pre-upgrade checklist and per-version breaking changes.

No manual CRD step is needed: the CRDs render from `chart/templates/crds/`
as templates, so `helm install` and `helm upgrade` apply them like any other
resource (they carry `helm.sh/resource-policy: keep`, so uninstall never
deletes them). See [CRD upgrades](upgrade-guide.md#crd-upgrades).

## Next steps

Once the platform is running, see the
[administrator guide](administrator-guide.md) to configure your first
agent, trigger, and connector. The guide includes a cookbook with
worked examples (code review, issue triage, comment Q&A,
issue → PR implementation).

For troubleshooting common deployment issues, see [docs/troubleshooting.md](troubleshooting.md).
