# Chart

Helm chart that deploys the entire AInsel platform into a single namespace.

## What it deploys

- The two operators ([`operators/agent`](../operators/agent/),
  [`operators/event-gateway`](../operators/event-gateway/)).
- The hub backend ([`services/hub`](../services/hub/)) with its `Ingress`.
- The frontend console ([`frontend`](../frontend/)) with its `Ingress`.
- PostgreSQL event queue and Postgres (in-cluster, optional).
- The MCP server ([`services/mcp`](../services/mcp/), opt-in).
- All CRDs (`Agent`, `AgentImage`, `WebhookConnector`).

## Usage

For the full deployment guide, see [`docs/deployment.md`](../docs/deployment.md).

The commands below use `<X.Y.Z>` for the chart version — the same string as
the release, with no `v` prefix (the git tag is `v<X.Y.Z>`, the chart version
is `<X.Y.Z>`). Find it on the
[releases page](https://github.com/ainsel-project/ainsel/releases); the
current release is `0.3.0`. The pull is anonymous — no registry login needed.

### Quickstart (local, zero auth)

For a first look on a local/dev cluster — nothing is exposed outside the
cluster, the hub runs without auth (auto-detected "local mode"), and you
access API and UI via port-forward:

```bash
helm upgrade --install ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
  --version <X.Y.Z> -n ainsel --create-namespace -f values-quickstart.yaml
kubectl -n ainsel port-forward svc/hub 8080:8080
curl http://localhost:8080/api/v1/stats
# UI (no-auth mode):
kubectl -n ainsel port-forward svc/frontend 8081:80
```

Without a checkout, fetch the overlay by raw URL first (note the `v` prefix
on the tag — the chart version has none):

```bash
curl -fsSL -o values-quickstart.yaml \
  https://raw.githubusercontent.com/ainsel-project/ainsel/v<X.Y.Z>/chart/values-quickstart.yaml
```

Note: `-n` must match the chart's `namespace` value (both `ainsel` above).

### Authentication modes

`auth.mode` selects how the platform authenticates users:

| mode    | Hub                        | Frontend              | Use when |
|---------|----------------------------|-----------------------|----------|
| _(empty)_ | legacy behavior: OIDC if configured, else auto no-auth when nothing is exposed | derived | upgrading existing installs |
| `none`  | no auth middleware         | "no auth" indicator   | port-forward or behind an edge auth proxy |
| `local` | username/password accounts, admin bootstrapped from a Secret | login form | exposed installs without an IdP (`values-local.yaml`) |
| `oidc+local` | OIDC and local accounts chained: local JWTs verified by the hub, everything else by the IdP | login chooser (SSO button + form) | gradual SSO migration or a break-glass local admin next to SSO |
| `oidc`  | external OIDC provider     | IdP redirect flow     | organization SSO (`values-example.yaml`) |

In `local` and `oidc+local` mode the chart generates `ainsel-local-admin`
(bootstrap admin password) and `ainsel-local-jwt` (signing key) Secrets
unless you point `auth.local.adminPasswordSecret` / `auth.local.jwtSecretSecret`
at your own. Users are managed via **Admin → Users** in the UI or the
`/api/v1/users` API. `oidc+local` bootstraps the local admin too — delete it
via **Admin → Users** if you want SSO-only identities despite the mode.

Install (released chart — the same command installs and upgrades):

```bash
helm upgrade --install ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
  --version <X.Y.Z> -n ainsel --create-namespace -f your-values.yaml
```

Upgrade to a new release:

```bash
helm upgrade ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
  --version <X.Y.Z> -n ainsel -f your-values.yaml
```

Single-namespace deployment with default values:

```bash
helm upgrade --install ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
  --version <X.Y.Z> --namespace ainsel --create-namespace
```

The chart does not render the target `Namespace` object unless
`createNamespace: true` is set — pre-creating the namespace yourself and then
installing also works.

See `values-example.yaml` for a starting point for your own
environment-specific overlay — without a checkout, fetch it with
`helm show values oci://ghcr.io/ainsel-project/charts/ainsel --version <X.Y.Z> > values.yaml`
(chart defaults) or the raw URL shown in the Quickstart (shipped overlays).

### From a source checkout (development)

Only for development work — a checkout of `main` installs unreleased changes,
and its default `image.tag` (which follows `appVersion`) may not correspond
to any published image set:

```bash
helm install ainsel . -n ainsel --create-namespace -f your-values.yaml
helm upgrade ainsel . -n ainsel -f your-values.yaml
```

Lint and render locally:

```bash
helm lint .
helm template . -f your-values.yaml
```

## Resource Sizing

The default values in `values.yaml` are the **small** tier — sized for a
single-node dev cluster with one or two users. For production deployments,
use one of the tier overlays. Without a checkout, fetch the overlay by raw
URL (note the `v` prefix on the tag) and install the released chart with it:

```bash
# Medium tier — ~10 active agents (estimated, not yet load-tested)
curl -fsSL -o values.yaml \
  https://raw.githubusercontent.com/ainsel-project/ainsel/v<X.Y.Z>/chart/values-medium.yaml
helm upgrade --install ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
  --version <X.Y.Z> -n ainsel --create-namespace -f values.yaml

# Large tier — ~100 active agents (estimated, not yet load-tested)
curl -fsSL -o values.yaml \
  https://raw.githubusercontent.com/ainsel-project/ainsel/v<X.Y.Z>/chart/values-large.yaml
helm upgrade --install ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
  --version <X.Y.Z> -n ainsel --create-namespace -f values.yaml
```

From a source checkout (development), run from the repo root, where both
paths resolve:

```bash
helm install ainsel ./chart -n ainsel --create-namespace -f chart/values-medium.yaml
```

| Component | Small (default) | Medium (~10 agents) | Large (~100 agents) |
|---|---|---|---|
| agentOperator | 50m/64Mi → 200m/256Mi | 100m/128Mi → 400m/512Mi | 300m/512Mi → 1/2Gi |
| eventGatewayOperator | 50m/64Mi → 200m/256Mi | 100m/128Mi → 400m/512Mi | 300m/512Mi → 1/2Gi |
| hub | 50m/128Mi → 200m/256Mi | 200m/512Mi → 500m/1Gi | 500m/1Gi → 2/4Gi |
| frontend | 10m/16Mi → 100m/64Mi | 50m/64Mi → 100m/128Mi | 100m/128Mi → 200m/256Mi |
| postgres | 50m/256Mi → 500m/512Mi | 200m/512Mi → 1/2Gi | 500m/1Gi → 2/4Gi |
| mcp | 50m/64Mi → 200m/128Mi | 100m/128Mi → 400m/256Mi | 300m/256Mi → 1/1Gi |

Values are shown as `requests → limits` (CPU/memory). Medium and large
tiers are **estimates** — measure under your actual workload and adjust.

StatefulSet storage sizes (`postgres.storage`)
are orthogonal to CPU/memory tiers. Scale storage independently based on
data volume and retention requirements.

### Fresh-install behavior and limitations

- **Namespace:** keep `createNamespace: false` (default) and use
  `--create-namespace` or a pre-created namespace. Rendering the namespace
  inside the chart fails ownership validation on Helm 3.x when the namespace
  already exists.
- **Auth:** `auth.mode` selects the authentication mode (see Authentication
  modes above). `oidc` requires a complete OIDC configuration; `local` shows a
  login form in the UI and bootstraps the admin credentials from chart-generated
  Secrets; `oidc+local` requires both halves (OIDC config **and** the local
  Secrets) and shows a login chooser offering SSO and the local form; `none`
  (and the auto-detected local mode of a quickstart install)
  runs the hub without auth middleware and the UI shows a no-auth indicator —
  only safe when nothing is exposed outside the cluster or an edge auth proxy
  sits in front of the ingress.
- **One event gateway operator per cluster:** released operator images
  (`0.1.0`) watch connector resources across all namespaces even though the
  chart sets `POD_NAMESPACE`. Running two AInsel releases in the same
  cluster makes their gateway operators fight over connector deployments.
  Namespace-scoped watching lands in a later operator release; until then
  keep a single release per cluster or set `eventGatewayOperator.enabled: false`
  on additional releases.
- **TLS with cert-manager:** when `networkPolicy.enabled` is true, the
  default-deny policy still allows ingress-controller traffic to cert-manager
  HTTP-01 solver pods (`networkPolicy.allowAcmeSolver`, default true), so
  http01 issuance works out of the box.

### Prometheus Alert Rules (bonus)

To install CPU throttling and OOM alert rules, enable the `prometheusRules`
key in your values file:

```yaml
observability:
  prometheusRules:
    enabled: true
```

This requires the `monitoring.coreos.com/v1` PrometheusRule CRD (installed
by the Prometheus Operator). The rules are disabled by default to avoid
install failures on clusters without the Prometheus Operator.

## Notable values

The complete key reference lives in
[docs/configuration.md](docs/configuration.md) — one table per key, linked
from here. Only genuinely notable (security- or install-critical) keys are
listed:

| Key | Default | Purpose |
|---|---|----|
| [`auth.mode`](docs/configuration.md#auth) | `""` (legacy) | Authentication mode: `oidc` / `local` / `oidc+local` / `none` |
| [`auth.allowInsecureNoAuth`](docs/configuration.md#auth) | `false` | Run hub without auth middleware — local/air-gapped testing only |
| [`auth.internalValidateSecretRef` / `auth.internalValidateSecret`](docs/configuration.md#auth) | disabled / deprecated literal | Internal credential through an existing Secret ref, or the deprecated literal with a chart-managed Secret; keep `auth.skillsMcpToken` separate |
| [`networkPolicy.enabled`](docs/configuration.md#networkpolicy) | `true` | Default-deny ingress; requires a policy-enforcing CNI |
| [`networkPolicy.allowAcmeSolver`](docs/configuration.md#networkpolicy) | `true` | Let ingress reach cert-manager HTTP-01 solver pods |
| [`agentEgress.proxy.enabled`](docs/configuration.md#agent-egress) | `false` | Replace open 443 agent egress with the in-cluster egress proxy, which enforces each agent's allow-list (platform, group and agent levels, set in the console — not in values); each entry also covers every subdomain of it, so keep lists as narrow as the domains you actually need; tools that ignore `HTTPS_PROXY` then fail closed — verify the agent runtime honors the proxy first |
| [`createNamespace`](docs/configuration.md#global) | `false` | Render a `Namespace` object; prefer `--create-namespace` |
| [`global.imageRegistry`](docs/configuration.md#global) | `ghcr.io/ainsel-project` | Registry prefix for every project image; each `*.image.repository` is a bare name. Set `""` to pull the pre-namespace Docker Hub images as written. Not applied to the bundled PostgreSQL image |
| [`eventGatewayOperator.clusterWideRbac`](docs/configuration.md#event-gateway-operator) | `true` | ClusterRole/CRB required by released operator images; one gateway operator per cluster while enabled |
| [`plugins.requireSignature`](docs/configuration.md#plugin-signing) | `true` | Plugin images must carry a signature the operator verifies; set `false` only if you trust your registry outright |
| [`postgres.auth.existingSecret`](docs/configuration.md#postgres) | `""` (auto-generated) | Bring your own DB credentials (keys `username`, `password`, `database`, `dsn`) |
| [`hub.platformExternalUrl`](docs/configuration.md#hub) | `""` (derived) | Externally-reachable platform URL used in generated links |
| [`migrations.skillsShape.enabled`](docs/configuration.md#migrations) | `true` | One-time `Agent.spec.skills` wrapper→list rewrite as a post-install/post-upgrade Job; the rewrite must follow the CRD apply, so turning it off leaves a manual step in the upgrade window |
| [`migrations.enabledTools.enabled`](docs/configuration.md#migrations) | `true` | One-time empty→explicit `Agent.spec.enabledTools` rewrite as a **pre**-upgrade Job; an empty grant now means no tools, so agents that never had one are granted their current set before any pod restarts. Turning it off leaves a manual step in the upgrade window |

Comments in `values.yaml` document every nested key; the tables in
[docs/configuration.md](docs/configuration.md) mirror them.

## CRDs

CRDs ship as chart templates (`templates/crds/`), so every `helm upgrade`
re-applies them and **schema changes reach existing clusters with the
release** — the chart never leaves a CRD frozen at install time. The CRD
manifests are generated by Kubebuilder in `operators/*/config/crd/bases/`
and copied here verbatim (plus a `helm.sh/resource-policy: keep`
annotation so uninstall never deletes CRDs). CI enforces the copy stays
in sync — `python3 scripts/check-crd-sync.py` fails the chart build if a
chart CRD drifts from its operator base.

## Reference

- [Deployment guide](../docs/deployment.md)
- [CRD reference](../docs/crd-reference.md)
- [Configuration reference](docs/configuration.md)