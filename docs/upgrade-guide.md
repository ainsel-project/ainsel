# Upgrade Guide

This guide covers how to upgrade an existing Ainsel installation to a newer chart version.

## General upgrade procedure

Before upgrading, complete these pre-upgrade steps:

1. **Back up the Postgres database and the other state described below.** Postgres contains agents' history, triggers, personas, skills, users, tokens, and plugin tables; Kubernetes resources, Secrets, and plugin-owned databases also need backups. See [Backup and restore](deployment.md#backup-and-restore) for the complete state inventory and restore order; a Postgres dump alone is not a complete backup.
2. **Read the changelog.** Review [`CHANGELOG.md`](https://github.com/ainsel-project/ainsel/blob/main/CHANGELOG.md) or the notes for the target version on the [releases page](https://github.com/ainsel-project/ainsel/releases). Breaking changes are listed first.
3. **Check for breaking changes.** See [Checking for breaking changes](#checking-for-breaking-changes) below.
4. **Fetch the released chart.** Charts are published to GHCR as OCI artifacts,
   one per release, tagged with the chart version:

   ```bash
   helm pull oci://ghcr.io/ainsel-project/charts/ainsel --version <X.Y.Z>
   ```

5. **Upgrade:**

   ```bash
   helm upgrade ainsel oci://ghcr.io/ainsel-project/charts/ainsel \
     --version <X.Y.Z> -n <namespace> -f values.yaml
   ```

   Only for development work — installing from a source checkout installs
   whatever `main` currently holds, including unreleased changes:

   ```bash
   helm upgrade ainsel ./chart -n <namespace> -f values.yaml
   ```

## Checking for breaking changes

`CHANGELOG.md` at the root of this repository is generated and maintained by [release-please](https://github.com/googleapis/release-please) from conventional commits, and the same content is published on each GitHub Release. Entries are grouped by type (*BREAKING*, *Features*, *Bug Fixes*, *Miscellaneous Chores*) and linked to their commits and PRs.

To check whether the new chart version introduces new or changed values, diff the default values between versions:

```bash
# Export the new chart's default values
helm show values oci://ghcr.io/ainsel-project/charts/ainsel --version <X.Y.Z> > new-values.yaml

# Compare against your current values.yaml
diff values.yaml new-values.yaml
```

This reveals keys that are new (you may need to add them) or keys that have been renamed or removed (you must update your `values.yaml` accordingly).

## CRD upgrades

This chart renders its CRDs from `chart/templates/crds/`, not from Helm's special `crds/`
directory, so `helm install` and `helm upgrade` apply them like any other resource: there is
no separate CRD step. They carry `helm.sh/resource-policy: keep`, so `helm uninstall` leaves
them (and every Agent, AgentImage and connector) in place.

CRDs are cluster-scoped. Two releases of this chart in one cluster share them, so upgrading
one release changes the schema under the other. Rehearse an upgrade in a separate cluster
(a [vcluster](https://www.vcluster.com/) in a namespace is enough), never in a second
namespace next to a live install.

A schema change takes effect on **read**, not only on write: the API server prunes fields the
new schema does not know from every object it serves. A release that changes the type of a
stored field therefore keeps the old shape readable until its migration has run; the version
notes below name each case (v0.3: `Agent.spec.skills`).

## Database migrations

The hub backend runs database migrations automatically at startup. When you upgrade the hub image, any pending migrations are applied when the new pod starts.

If a migration fails, the hub pod will crash-loop. Diagnose with:

```bash
kubectl logs -n <namespace> deployment/ainsel-hub
```

Look for migration error messages near the top of the log output.

**Always back up Postgres before upgrading.** If a migration produces unexpected results, the only safe recovery path is to restore from the backup taken before the upgrade.

### Migration history integrity

Besides `schema_migrations`, the hub keeps a `schema_history` table with one row per applied migration version and a checksum of the migration file as it was when it was applied. On every startup it compares those rows against the migrations shipped in the image.

This exists because `schema_migrations` stores only the *highest* applied version. A deployment that has been taken to version 27 cannot tell that the file behind version 26 was replaced — `Up()` sees nothing to do and reports success, while the schema keeps a hole. Queries against the missing column then fail on every request, with a hub pod that started clean.

If the recorded checksum for an applied version differs from the file shipping now, the hub refuses to start:

```
migration history drift: applied version 26 does not match migration file 26 (recorded 3f2a1c9d…, file 8b41e0aa…). Migrations must never be renumbered or edited once deployed…
```

Recover by making the database and the history agree on what is actually applied:

1. Check what the schema really has, against the named migration file:
   ```bash
   kubectl -n <namespace> exec statefulset/postgres -- \
     psql -U <user> -d <db> -c '\d <table>'
   ```
2. Bring the schema in line with the code — apply the DDL the skipped migration would have run (an `ADD COLUMN` that is missing), or undo an extra change.
3. Tell the history to re-record that version, then restart the hub. The row is re-derived from the shipping file on the next startup:
   ```sql
   DELETE FROM schema_history WHERE version = 26;
   ```

A database migrated before `schema_history` existed is not drift: on its first startup with this check, every version already recorded in `schema_migrations` is trusted and written as the baseline. Rolling back to an older image is likewise allowed — recorded versions with no file are the shape of a rollback, and these migrations are additive.

## Migrating triggers from CRD storage

If your installation still stores triggers as `Trigger` / `CronTrigger`
custom resources, run the one-time `migrate-triggers` tool after upgrading so
those triggers land in the hub's Postgres database:

```bash
HUB_DB_URL=postgres://user:pass@host:5432/dbname?sslmode=disable \
KUBECONFIG=/path/to/kubeconfig \
go run ./services/hub/cmd/migrate-triggers
```

- `HUB_DB_URL` is required; `HUB_NAMESPACE` (default `ainsel`) selects the
  namespace the CRs are read from.
- The cluster is reached via `KUBECONFIG` or, when run in-cluster, via the
  ServiceAccount's credentials — which then need read access to `Trigger` and
  `CronTrigger` CRDs in that namespace.
- The tool is **idempotent**: triggers whose IDs already exist in the database
  are skipped, so a partial run can simply be re-executed.

The package doc comment in
[`services/hub/cmd/migrate-triggers/main.go`](https://github.com/ainsel-project/ainsel/blob/main/services/hub/cmd/migrate-triggers/main.go)
is the source of truth for usage.

## Migrating the skills wrapper to a list

`Agent.spec.skills` changed from the wrapper object `skills: {items: […]}` to a plain
list. The hub and the agent operator read both shapes (the Go type decodes the wrapper as
the same list), and the CRD keeps `spec.skills` schemaless for this release
(`x-kubernetes-preserve-unknown-fields`): with `type: array` the API server would prune
the wrapper's `items` on every read, and the selection would be gone before anything
could migrate it. A later release requires the list again, so run the one-time rewrite
after applying the new CRDs:

```bash
kubectl apply -f chart/templates/crds/
kubectl exec deploy/hub -n <namespace> -- /hub migrate-skills-shape -n <namespace>
```

- The chart runs this for you: the `migrations.skillsShape` hook Job is a
  `post-install,post-upgrade` hook, so it runs after the chart applies the CRDs — the
  ordering the rewrite needs. Set `migrations.skillsShape.enabled: false` to opt out.
- `-n` selects the namespace (default `$HUB_NAMESPACE`, then `ainsel`);
  `--all-namespaces` covers a multi-namespace install; `--dry-run` reports without writing.
- It needs no database and starts nothing, so it runs from the hub image in any cluster
  the hub's own ServiceAccount can reach — the ServiceAccount already has
  `get`/`list`/`patch` on `ainsel.dev/agents`.
- It prints one line per agent — what shape it found and what it did — and exits non-zero
  when it left something alone, so a hook Job failure means "read this output".

Per object:

| stored `spec.skills` | what happens |
|---|---|
| absent | skipped |
| a list, including `[]` | skipped, never rewritten — this is what makes a second run a no-op and keeps an explicit `[]` as `[]` |
| `{items: [ids…]}` | rewritten to the same list |
| `{}`, `{items: []}`, `{items: null}` | rewritten to an explicit `[]` — never `null`, never removed |
| anything else (string, number, a wrapper holding a non-string) | reported and skipped, counted as an error |

Assert the empty-selection case against the Kubernetes object, not the hub's response:

```bash
kubectl get agent <name> -n <namespace> -o jsonpath='{.spec.skills}'   # -> []
```

The hub's REST response omits an empty list because `AgentSpec.Skills` is `omitempty`, so
`[]` and absent are indistinguishable there — and both mean "no skills".

The implementation is
[`services/hub/cmd/hub/migrate_skills.go`](https://github.com/ainsel-project/ainsel/blob/main/services/hub/cmd/hub/migrate_skills.go);
it reads `spec.skills` as unstructured JSON on purpose, since the typed decode is what fails
on the old shape.

## Granting tools explicitly (empty `enabledTools`)

`Agent.spec.enabledTools` is a grant, and an empty one now grants **nothing**. Until now an
agent with no grant was unrestricted: the `ainsel-tools` pi extension passed every tool through
and the agent could use everything its image ships. That default is gone — an unset or empty
`AGENT_TOOLS` denies every tool, so an agent with no grant can use none
([issue #368](https://github.com/ainsel-project/ainsel/issues/368)). Nothing about a
non-empty grant changes.

This is the one upgrade change that can take tools away from a working agent, so the chart
migrates agents **before** the new images run: the `migrations.enabledTools` hook Job is a
`pre-upgrade` hook, and it writes each agent's current effective set into `spec.enabledTools`.
By the time the deny-all runtime replaces the old pod, every agent already names the tools it
had. Set `migrations.enabledTools.enabled: false` to opt out — and then grant tools by hand,
because agents with no grant come up with none.

```bash
# What the migration would write, without writing it:
kubectl exec deploy/hub -n <namespace> -- /hub migrate-enabled-tools -n <namespace> --dry-run
# Or by hand after an upgrade that skipped the hook:
kubectl exec deploy/hub -n <namespace> -- /hub migrate-enabled-tools -n <namespace>
```

- `-n` selects the namespace (default `$HUB_NAMESPACE`, then `ainsel`); `--all-namespaces`
  covers a multi-namespace install; `--dry-run` reports without writing.
- It needs no database and starts nothing, so it runs from the hub image in any cluster the
  hub's own ServiceAccount can reach — the ServiceAccount already has
  `get`/`list`/`patch` on `ainsel.dev/agents`.
- It prints one line per agent — what it found and what it wrote — and exits non-zero when it
  left something alone, so a hook Job failure means "read this output".
- It is idempotent: an agent that already has a grant is skipped, which is also what makes a
  second run a no-op.

Per agent, `spec.enabledTools` is written as:

| state | what is written |
|---|---|
| a non-empty list | nothing — the agent's own grant stands |
| absent or `[]`, image resolves | the image's `spec.tools[].name` list, plus one `mcp__<server>` per effective MCP server |
| the same, but the agent pins `spec.mcp.servers` | only those servers are named; an agent that pinned none of them gets none |
| the same, but the image has no tools and no servers | nothing — there is nothing to grant, and the agent keeps none |
| absent or `[]`, imageRef missing or unresolvable | reported and counted as an error; the agent is left alone |

The effective MCP server set is the agent's own `spec.mcp.servers` when it pins a list (even an
empty one), and the image's `spec.mcpServers` while it does not — the same rule the operator
applies when it builds the pod.

**Verify** an agent kept its tools — the list should match what it used before the upgrade:

```bash
kubectl get agent <name> -n <namespace> -o jsonpath='{.spec.enabledTools}{"\n"}'
```

Then run a task that uses a tool, and check the runtime log names the grant rather than
denying everything:

```bash
kubectl logs deploy/<agent> -n <namespace> | grep "ainsel-tools: enforcing tool grant"
```

Server-level names (`mcp__<server>`, or the bare `<server>`) are accepted by the hub for a
server the agent effectively has, alongside the catalog names. The runtime expands one into
that server's whole tool family, so a server added to the image later is granted without
editing the agent. A full MCP tool name (`mcp__<server>__<tool>`) still has to be a catalog
entry.

The implementation is
[`services/hub/cmd/hub/migrate_enabled_tools.go`](https://github.com/ainsel-project/ainsel/blob/main/services/hub/cmd/hub/migrate_enabled_tools.go);
it reads agents unstructured, because the field it writes is the one whose absence it is
repairing.

## Rolling back

List available revisions:

```bash
helm history ainsel -n <namespace>
```

Roll back to a previous revision:

```bash
helm rollback ainsel <revision> -n <namespace>
```

> **Important:** Rolling back the Helm release restores the previous Kubernetes resources (Deployments, ConfigMaps, etc.) and the previous image versions. It does **not** reverse any database migrations that have already run. If the migration must be reversed, restore the Postgres database from the backup taken before the upgrade.

## Version-specific notes

### Unreleased

#### `GET /api/v1/me` is gone

`GET /api/v1/me` echoed the `Remote-User`, `Remote-Name`, `Remote-Email` and
`Remote-Groups` request headers as the caller's identity, so any client could
forge them ([#457](https://github.com/ainsel-project/ainsel/issues/457)). The
route is removed and now answers `404`. Use `GET /api/v1/auth/me`, which answers
from the authenticated credential; the console already does.

#### Webhooks that repeat a delivery id no longer run agents twice

The webhook receiver now builds the event id from the sender's delivery id
(`X-GitHub-Delivery`, `X-Forgejo-Delivery`, `X-Gitea-Delivery`,
`X-Gogs-Delivery`, or the header named in the connector's new optional
`spec.deliveryHeader`), as `evt_<connector>_d_<SHA-256 of the delivery id>`. The
hub already drops an event whose id it has seen, so a request that repeats a
delivery id becomes a no-op
([#452](https://github.com/ainsel-project/ainsel/issues/452)). A request with no
delivery header keeps the time-based id.

What the sender's redeliver button does depends on the sender:

- **GitHub** repeats the original id, so redelivering an event the hub has
  already stored does nothing. It can no longer be used to run agents again.
- **Forgejo and Gitea** send a new id, so a manual redelivery is still a new
  event and runs agents again.

Apply the updated `WebhookConnector` CRD (see [CRD upgrades](#crd-upgrades))
before setting `deliveryHeader`.

#### Egress allow-lists move into the hub

The egress proxy now enforces a list per agent, made of platform, group and
agent levels ([#478](https://github.com/ainsel-project/ainsel/issues/478)).
The lists are hub data, edited in the console, and the Squid proxy is replaced
by the project's own `ainsel-egress-proxy` image.

- **Proxy off (the default): nothing changes.** The render is byte-identical.
- **Proxy on: re-enter your list before upgrading the chart.**
  `agentEgress.proxy.allowedDomains` and `agentEgress.proxy.presets` are gone,
  and the render **fails** while either is still set — ignoring them would
  turn your allow-list into "allow everything". So:
  1. Upgrade the hub first, or upgrade with the proxy temporarily disabled.
  2. Enter the old list as the platform list: Settings → Egress, or
     `update_platform_egress` with the same `domains` and `presets`.
  3. Remove both values from your values file and upgrade with the proxy on.
- **An empty list now allows everything** at its level. The old chart refused
  an empty list; the hub decides now, and empty at every level means open.
- **Agents need their own hub tokens.** The proxy identifies an agent by the
  token from [Every agent gets its own hub token](#every-agent-gets-its-own-hub-token);
  pods are restarted by the operator to pick up the new `HTTPS_PROXY`.
  Sidecars without an `mcpPath` hold no token and can no longer tunnel through
  the proxy.
- Denied hosts are logged by the proxy as JSON lines with the agent's name
  (`"msg":"egress denied"`), not as Squid `TCP_DENIED/403` lines.

#### Every agent gets its own hub token

The agent-operator now mints a token per Agent into the Agent-owned Secret
`agent-<name>-hub-token` and hands it to the agent's runtime and MCP sidecars as
`AINSEL_AGENT_TOKEN` ([#458](https://github.com/ainsel-project/ainsel/issues/458)).
The hub reads the calling agent from it, so one agent can no longer fetch
another's tasks, write its logs, read its chat sessions or call a plugin as it.
See [Agent tokens](security-hardening.md#agent-tokens).

Nothing has to be configured. On upgrade, every agent pod restarts once: the pod
template gains the new env entry, and the token Secret joins the secret hash.
The shared internal secret keeps working on agent routes, so agents on a custom
image whose runner predates agent tokens are not locked out. Once every agent
runs a current image, set `auth.requireAgentTokens: true` to refuse the shared
secret there.

#### Moving the internal-validation credential to a Secret

`auth.internalValidateSecret` is deprecated. The chart now puts the credential
in a Secret and passes it to the hub, MCP server, agent operator, and event
gateway operator with `secretKeyRef`; the literal no longer appears in their
pod specs. With only the literal set, the chart manages Secret
`ainsel-internal-validate` with key `secret`. To use an existing Secret instead,
set `auth.internalValidateSecretRef.name` and `.key`; the ref takes precedence
over the literal and the chart does not create its own Secret.

Before upgrading from a release that only had the literal, create an existing
Secret in the release namespace using the same token (replace the placeholder,
not the key name):

```bash
kubectl -n <namespace> create secret generic internal-validate-existing \
  --from-literal=secret='<same-token>'
```

If the new chart already created `ainsel-internal-validate`, you can instead
reference that Secret directly; do not create a duplicate with the same name.
Then configure the ref (you may leave the literal in place for the first
upgrade):

```yaml
auth:
  internalValidateSecretRef:
    name: internal-validate-existing
    key: secret
  # internalValidateSecret: "<same-token>"  # optional during the transition
```

Upgrade and verify that internal endpoints still authenticate. Afterwards,
remove `auth.internalValidateSecret` from the values file. The chart-managed
Secret has `helm.sh/resource-policy: keep`, so switching to a ref with the same
Secret name does not delete it during that upgrade. The existing Secret must
remain in the release namespace because `secretKeyRef` has no namespace field.

Optional domain-filtered agent egress proxy (`agentEgress.proxy`).

The chart can now restrict agent pods to an allow-list of HTTPS domains instead
of the open 443/TCP egress rule ([#356](https://github.com/ainsel-project/ainsel/issues/356)).
**Default-off: with `agentEgress.proxy.enabled: false` (the default) existing
installs keep the current egress posture.** Two render changes apply in both
modes:

- **Changed: agent DNS egress is scoped to the cluster DNS pods.** The
  `agent-egress` policy's port-53 rule no longer allows "any destination" (a
  DNS-tunneling exfil path). It matches the DNS pods by namespace
  (`networkPolicy.dnsServerNamespace`, default `kube-system`) **and** by pod
  label (`networkPolicy.dnsPodSelector`, default `k8s-app: kube-dns`). Both
  need to describe your cluster: if your DNS does not run in `kube-system`, set
  the namespace; if its pods do not carry `k8s-app: kube-dns` — OpenShift
  labels them `dns=default` — set the selector too, or agent pods lose name
  resolution. `helm template | grep -A2 'k8s-app\|dns:'` is not enough to
  check this; look at the DNS pods themselves:
  `kubectl -n kube-system get pods -L k8s-app,dns`.
- **Fixed: the dangling `TODO(#652)` references** in the chart now point at #356.

Enabling the proxy (`agentEgress.proxy.enabled: true`; the allow-lists moved
into the hub later, see [Egress allow-lists move into the hub](#egress-allow-lists-move-into-the-hub))
**is** behavior-breaking
for tools that ignore `HTTP(S)_PROXY`: with the open 443 rule gone they fail
closed. Verify the agent runtime itself completes a task through the proxy
before enabling it in production (Node's built-in `fetch` ignores `HTTPS_PROXY`
without a proxy-aware dispatcher). In-cluster HTTPS LLM endpoints need
`agentEgress.proxy.noProxy` **and** a matching `agentEgress.proxy.extraEgress`
rule. See
[network-policies.md](network-policies.md#domain-filtered-https-egress-agentegressproxy)
for the full picture.

### Upgrading from v0.3 to v0.4

No Postgres migration, no new required `values.yaml` key and no CRD schema change: the only
CRD edit is a rewritten description on `AgentImage.spec.tools[].disabled`. Upgrade as in
[General upgrade procedure](#general-upgrade-procedure); there is nothing to do before or
after it except the checks below.

#### Before the upgrade

1. **Look for clients of the agent-image API.** Anything of yours that sends or reads
   `enabled` on an image tool (scripts, plugins, MCP clients) keeps working on requests —
   the field is accepted and ignored — but a reader that expects `enabled` in a response
   will no longer find it.
2. **Look for clients that branch on `403`.** See *Denied resource access answers 404* below.

#### What changed

- **Breaking: the image tool enable/disable switch is removed.** Since the grant moved to
  `Agent.spec.enabledTools` ([#244](https://github.com/ainsel-project/ainsel/issues/244)),
  an image tool's *Enabled/Disabled* switch restricted nothing — an agent that names a tool
  gets it regardless of what the image page showed. Switching a tool "Disabled" there was a
  cosmetic state, not a control. The console no longer renders the per-tool checkbox, the
  bulk *All on*/*All off* buttons or any `N/M on` counters on the image's Tools tab, and
  `enabled` is gone from the hub's agent-image request and response (a request that still
  sends it is accepted and the field ignored). `AgentImage.spec.tools` stays: it is the
  catalog the runtime provides and what grants are validated against. The CRD's
  `spec.tools[].disabled` field is deprecated — the hub never reads or writes it, a stored
  value survives untouched so existing objects still decode, and it is dropped with the
  next schema tightening. Nothing about an agent's effective tool set changes because of
  this removal; what preserves (or narrows) today's effective sets is the
  `Agent.spec.enabledTools` grant migration
  ([#368](https://github.com/ainsel-project/ainsel/issues/368)): an empty grant now means
  *every* tool the image provides, a non-empty one is a hard limit.

- **Denied resource access answers non-admins `404`, not `403`.** The resource authz guards
  now return the same opaque `404` a missing resource gets, so a caller cannot confirm that
  another tenant's agent, connector or invocation exists
  ([#390](https://github.com/ainsel-project/ainsel/issues/390)). `403` remains for group
  and admin gates. A client that treats `403` as "exists but forbidden" must treat `404`
  the same way. See [Access Control](access-control.md) and the *Access* notes in the
  [API reference](api-reference.md).
- **Turn-timeout nack is retained and shown.** A task that hit the turn ceiling and later
  completed is badged in the console, and the runner's nack wording changed so the hub can
  match it. Roll the hub and the agent runtime images forward together, so the hub and
  runner agree on the wording.
- **Plugin pages can open an authenticated WebSocket.** The hub accepts a bearer token on
  plugin WebSocket upgrades. Additive; nothing to configure.
- **Console layout classes for plugin pages** (`.stack`, `.cluster`, `text-link` and
  others) are new, and `.cluster` now uses the same gap scale as `.stack`. A plugin page
  that already used `.cluster` may render with different spacing.
- **Frontend image pinned to `nginx:1.31.9-alpine`** for upstream CVE fixes.

#### Rolling back

`helm rollback ainsel <revision> -n <ns>` is safe: v0.4 ran no database migration and
changed no stored object. A tool entry written with the deprecated `disabled` flag
survives either direction untouched.

### Upgrading from v0.2 to v0.3

One ordered procedure for the whole jump, rehearsed end to end in a vcluster with
ingress-nginx (v0.2.0 chart and images, upgraded to the v0.3 chart). The sections after this
one explain each change; this one says what to do and in which order. Three one-time
migrations run as chart hook Jobs and need nothing from you: `skills` wrapper → list,
missing `llm.provider` → `ollama-cloud`, an empty `spec.enabledTools` → the tools the agent
had (before the upgrade, so nothing is taken away), and (on every upgrade) the Postgres
migrations.

Replace `<ns>` with your namespace in every command.

#### Before the upgrade — nothing changes yet

1. **Back up Postgres** (bundled database; use your own tooling for an external one):

   ```bash
   kubectl -n <ns> exec postgres-0 -- sh -c 'pg_dumpall -U "${POSTGRES_USER:-postgres}"' \
     > ainsel-pg-before-0.3.sql
   ```

2. **Snapshot the custom resources.** Rolling back needs this file (step 12); Postgres does
   not hold agents or images.

   ```bash
   kubectl -n <ns> get agents,agentimages,webhookconnectors -o yaml > ainsel-crs-before-0.3.yaml
   ```

3. **Inventory what will behave differently.** Each command prints the objects affected; an
   empty result means nothing to do.

   a. Agents whose tool list becomes a hard limit and does not include `bash`. They lose every
      binary their image ships. Add `bash` to the list — do not empty it, which since this
      release grants nothing at all (see
      [Granting tools explicitly](#granting-tools-explicitly-empty-enabledtools)):

      ```bash
      kubectl -n <ns> get agents -o json | jq -r '.items[]
        | select((.spec.enabledTools // []) | length > 0 and (index("bash") | not))
        | "\(.metadata.name)\t\(.spec.enabledTools | join(","))"'
      ```

   b. Skills enabled on an image. v0.3 drops image-level skills, and agents that inherited
      them end up with none. Keep both lists for step 9:

      ```bash
      kubectl -n <ns> get agentimages -o json | jq -r '.items[]
        | select((.spec.enabledSkills // []) | length > 0)
        | "\(.metadata.name)\t\(.spec.enabledSkills | join(","))"' > image-skills.tsv
      kubectl -n <ns> get agents -o json | jq -r '.items[]
        | select(.spec.skills == null)
        | "\(.metadata.name)\t\(.spec.imageRef.name)"' > inheriting-agents.tsv
      ```

   c. Every explicit skill selection, to check the migration against in step 11:

      ```bash
      kubectl -n <ns> get agents -o json | jq -r '.items[]
        | select((.spec.skills.items // []) | length > 0)
        | "\(.metadata.name)\t\(.spec.skills.items | join(","))"' > agent-skills.tsv
      ```

   d. Agents with `spec.pause`. Pause was never enforced and the field is pruned. If you
      meant it, set the agent's replicas to `0` after the upgrade (console: the agent's
      runtime settings):

      ```bash
      kubectl -n <ns> get agents -o json | jq -r '.items[] | select(.spec.pause != null) | .metadata.name'
      ```

   e. Registries your agent images come from (an image without a host, like
      `dpinsel/ainsel-pi`, is Docker Hub and prints nothing). Add every plain-HTTP one to
      `agentOperator.insecureRegistries` in step 4, or its agents stop restarting when the
      image is rebuilt:

      ```bash
      kubectl -n <ns> get agentimages -o json | jq -r '.items[].spec.imageURL
        | split("/") | select(length > 1 and (.[0] | test("[.:]") or . == "localhost")) | .[0]' | sort -u
      ```

4. **Update `values.yaml`.** Helm ignores unknown keys, so a key under its old name silently
   falls back to the chart's defaults:
   - rename `ui:` → `frontend:` and `connectorOperator:` → `eventGatewayOperator:`;
   - delete `mcp.resourceUrl` and any `TASK_CLAIM_TIMEOUT_SECONDS` in `hub.extraEnv`;
   - images: drop pinned `image.tag` values unless you mean to pin a build — an empty tag
     follows the chart's `appVersion`. Either use bare names under the default
     `global.imageRegistry` (`ghcr.io/ainsel-project`), or keep full names like
     `dpinsel/ainsel-hub-backend` and set `global.imageRegistry: ""`; in that case also set
     `hub.defaultAgentImage.repository` to a full name, or new agents get the bare
     `ainsel-pi`, which nothing publishes;
   - add the hosts from step 3e to `agentOperator.insecureRegistries`.

   Then compare against the new defaults: `helm show values oci://ghcr.io/ainsel-project/charts/ainsel --version <X.Y.Z>`.

5. **Update everything outside the chart that names the old world:** manifests or
   dashboards using `hub-backend.<ns>.svc` (now `hub.<ns>.svc`), scripts calling
   `/api/v1/agents/{name}/pause` or `/api/v1/metrics/*`, clients that send
   `skills: {items: …}` (send a plain list; the API answers `400`), and GitOps manifests that
   still set `spec.pause`.

#### During the upgrade

6. **Delete the old Ingresses** (ingress-nginx only). The new `hub` and `frontend` Ingresses
   claim the same host and path, and the admission webhook refuses them while the old ones
   exist. In the rehearsal, skipping this made `--atomic` roll the upgrade back cleanly, CRDs
   and agents included, so a refused upgrade is safe to retry. The console and API are
   unreachable from here until step 7 finishes:

   ```bash
   kubectl delete ingress hub-backend hub-frontend -n <ns> --ignore-not-found
   ```

7. **Upgrade:**

   ```bash
   helm upgrade ainsel oci://ghcr.io/ainsel-project/charts/ainsel --version <X.Y.Z> \
     -n <ns> -f values.yaml --atomic --wait --timeout 10m
   ```

   New Deployments under the new names replace the old ones (about 20 s in the rehearsal),
   then the `ainsel-migrate-skills-shape` and `ainsel-migrate-llm-provider` hook Jobs run.

#### After the upgrade

8. **Read the migration Jobs' logs** — one line per agent each:

   ```bash
   kubectl -n <ns> logs job/ainsel-migrate-skills-shape
   kubectl -n <ns> logs job/ainsel-migrate-llm-provider
   ```

9. **Re-select the image-level skills** on the agents that inherited them (step 3b): for each
   agent in `inheriting-agents.tsv`, select the skills its image listed in `image-skills.tsv`,
   in the console (the agent's Skills section) or with
   `PUT /api/v1/skills/{id}/assignments/{agentName}`.

10. **Rewrite the hub address stored on agents and images.** They still name
    `hub-backend.<ns>.svc`, which the upgrade deleted; plugin tools and hub calls fail in every
    task pod until this runs:

    ```bash
    for kind in agents agentimages; do
      for name in $(kubectl get "$kind" -n <ns> -o json \
          | jq -r '.items[] | select((.spec | tostring) | test("hub-backend\\.<ns>\\.svc")) | .metadata.name'); do
        kubectl get "$kind" "$name" -n <ns> -o json \
          | jq '.spec |= walk(if type == "string" then gsub("hub-backend\\.<ns>\\.svc"; "hub.<ns>.svc") else . end)' \
          | kubectl replace -f -
      done
    done
    ```

11. **Verify.** Done when all of these hold:

    ```bash
    kubectl -n <ns> get agents                      # every agent Ready=True
    kubectl -n <ns> get agents,agentimages -o json | grep -c 'hub-backend\.'   # 0
    kubectl -n <ns> get agents -o json | jq -r '.items[]
      | select((.spec.skills // []) | length > 0)
      | "\(.metadata.name)\t\(.spec.skills | join(","))"'
    #   ^ agent-skills.tsv, plus the skills re-selected in step 9
    ```

    Then open the console and one agent's detail page.

#### Rolling back

12. `helm rollback ainsel <revision> -n <ns>` restores the v0.2.0 Deployments, Ingresses and
    CRDs. It does not restore data: Postgres migrations stay applied, and the agents now store
    `skills` as a list, which the v0.2.0 schema cannot read. Restore Postgres from step 1, then
    re-apply the snapshot from step 2 (strip `metadata.resourceVersion`, `metadata.uid` and
    `status` first).

#### New in v0.3 that needs configuration before first use

- **Plugins** are new, and `plugins.requireSignature` defaults to `true`. Until
  `plugins.signing` names a trusted key or keyless identity, no plugin becomes Ready. See
  [Plugins](administrator-guide.md#plugins) in the administrator guide.

### v0.3 change reference

#### Images move to a project-owned registry namespace

- **Breaking: the default image registry is now `ghcr.io/ainsel-project`.** The chart
  defaults point there, and the hub's `HUB_DEFAULT_AGENT_IMAGE` and
  `CONNECTOR_IMAGE_WEBHOOK` follow them — the operators have no image default of their
  own, they run whatever image the chart hands them. The `dpinsel/ainsel-*` images on
  Docker Hub are not deleted and stay pullable, but they are a mirror, and **the mirror
  stops being written the moment this merges**: a Docker Hub push happens only while the
  `DOCKERHUB_NAMESPACE` repository variable is set, and it is unset. Anyone tracking
  `:dev` or `:latest` on the currently released chart therefore keeps getting the old
  Docker Hub images and silently stops receiving new builds. **Action:** move to the
  `ghcr.io/ainsel-project/ainsel-*` names (the chart default from this version on), or
  set `DOCKERHUB_NAMESPACE` on your own fork if you want the mirror to keep up.
  No chart release ships with the GHCR default before the packages below are published
  and publicly pullable — see
  [First release after the namespace switch](maintenance.md#first-release-after-the-namespace-switch).
- **Breaking: `*.image.repository` is a name, not a full reference.** `global.imageRegistry`
  (default `ghcr.io/ainsel-project`) is prepended to it. A values file that pins
  `repository: dpinsel/ainsel-hub-backend` now renders
  `ghcr.io/ainsel-project/dpinsel/ainsel-hub-backend`, which does not exist.
  **Action:** either set the repository back to the bare name and move the registry to
  `global.imageRegistry`, or set `global.imageRegistry: ""` to keep the old rendering
  verbatim. A repository whose first path segment is a hostname (`registry.example.com/team/x`)
  is treated as a full reference and is never prefixed.
- **Unchanged: the bundled PostgreSQL image.** `postgres.image.repository` stays
  `postgres` on Docker Hub. It is upstream content, not a project artifact, and
  prefixing it would point the chart at an image nobody publishes.
- **Action for anyone who pinned a digest.** A digest is registry-scoped, so
  `image.digest` values from a `dpinsel/ainsel-*` pull do not resolve on GHCR. Clear
  the digest and let the tag resolve, or re-pin from the new registry.
- **Action for forks.** Nothing to do — the namespace is derived from the repo owner,
  so a fork publishes to `ghcr.io/<your-owner>/ainsel-*` and its chart follows it with
  no variables and no new secrets. See
  [Where images come from](../CONTRIBUTING.md#where-images-come-from).

#### Chart component names aligned with the code

The chart's template directories, resource names and labels now use one
vocabulary, matching the code layout (`operators/agent`, `operators/event-gateway`,
`services/hub`, `frontend/`):

| Old name | New name |
|---|---|
| `hub-backend` | `hub` |
| `hub-frontend` | `frontend` |
| `k8s-ai-agent-operator` | `agent-operator` |
| `k8s-event-source-gateway-operator` | `event-gateway-operator` |

- **Renamed: Kubernetes resource names.** Deployments, Services, ServiceAccounts,
  Roles/RoleBindings, Ingresses and the hub ServiceMonitor are created under the new
  names, and the `app.kubernetes.io/component` / `app.kubernetes.io/name` selector
  labels change with them. Because selector labels are immutable, `helm upgrade`
  does not rename in place: it rolls out **new** Deployments under the new names
  and removes the old ones. Expect a brief cold start of each component during
  the upgrade.
- **Renamed: values keys (breaking, no alias).** `connectorOperator` →
  `eventGatewayOperator` and `ui` → `frontend`. Helm ignores unknown keys, so a
  stale `ui:` or `connectorOperator:` block silently falls back to defaults —
  rename the keys in your `values.yaml` before upgrading.
- **Changed: in-cluster service DNS.** The hub is now reached as
  `http://hub.<namespace>.svc.cluster.local:8080` (was `hub-backend.…`). Update
  any custom manifests, scripts or dashboards that hard-coded the old names.
- **Action: delete the old Ingresses before upgrading** (ingress-nginx). The new
  `hub` and `frontend` Ingresses claim the same host and path as `hub-backend` and
  `hub-frontend`, and Helm creates them before it deletes the old ones.
  ingress-nginx's admission webhook refuses an Ingress whose host and path are
  already taken, so the upgrade fails (`... is already defined in ingress
  <namespace>/hub-backend`) and `--atomic` rolls it back. Remove the pair first;
  the upgrade recreates the routes, so the console and API are unreachable only
  until it does:
  ```bash
  kubectl delete ingress hub-backend hub-frontend -n <namespace> --ignore-not-found
  ```
- **Action: rewrite the hub address stored on agents and images.** The hub copies
  an MCP registry row's URL into each Agent and AgentImage that attaches it (a
  snapshot), and images carry the hub's URL in their env. Those copies still name
  `hub-backend.<namespace>.svc`, a Service the upgrade deletes, so plugin tools
  and hub calls fail in every task pod. After the upgrade, rewrite them in place:
  ```bash
  for kind in agents agentimages; do
    for name in $(kubectl get "$kind" -n <namespace> -o json \
        | jq -r '.items[] | select((.spec | tostring) | test("hub-backend\\.<namespace>\\.svc")) | .metadata.name'); do
      kubectl get "$kind" "$name" -n <namespace> -o json \
        | jq '.spec |= walk(if type == "string" then gsub("hub-backend\\.<namespace>\\.svc"; "hub.<namespace>.svc") else . end)' \
        | kubectl replace -f -
    done
  done
  ```
- **Unchanged:** container image repositories (renaming a component never changes the
  image it runs; how a repository resolves is the registry-namespace note above),
  the `ainsel-mcp` and `postgres` resources, secret names (`ainsel-hub-db`,
  `ainsel-local-admin`, `ainsel-local-jwt`, `ainsel-plugin-credentials`), and the
  `app.kubernetes.io/managed-by: agent-operator|connector-operator` labels that the
  operators stamp on resources they create.

#### The agent's LLM provider is required and validated

- **Changed: creating an agent without `llm.provider` returns `400`.** The hub
  now rejects a create request whose `llm.provider` is missing or not one of
  `ollama-cloud`, `opencode`, `alibaba-cloud`, `openai`, `anthropic`, `google`,
  `custom`, and names the valid ids. On update, an empty or absent provider
  still leaves the stored one unchanged; an unknown one is now a `400`.
  **Action:** set `llm.provider` in any script, IaC or REST client that
  creates agents.
- **Migrated: existing agents without a provider.** v0.2.0's operator ran an
  empty provider as `ollama-cloud`; the operator now refuses such an agent
  (`Ready=False` / `InvalidLLMProvider`). The chart's `migrations.llmProvider`
  hook Job (enabled by default) sets `ollama-cloud` on every agent where the
  provider is empty, so they keep running on the backend they used. It logs one
  line per agent; `--dry-run` reports without writing:
  `kubectl exec deploy/hub -n <namespace> -- /hub migrate-llm-provider -n <namespace> --dry-run`.
- **New: `TemperatureApplied` condition.** `llm.temperature` only reaches the
  OpenAI-compatible providers. On `openai`, `anthropic` and `google` the
  condition reads `False` (reason `TemperatureNotSupported`). A temperature
  stored while the agent used an OpenAI-compatible provider stays on the spec
  after a switch to one of these three, and the condition stays `False`; clear
  it with `kubectl` if the warning should go away. The console hides the
  field for these providers.

#### Tools and skills belong to the agent, not the image

An `AgentImage` is now a **runtime profile**: the container, its environment, and the
capability catalog it ships (`spec.tools`). What an agent may use is selected on the
**agent**. Three consequences:

- **Removed: `AgentImage.spec.enabledSkills`.** Images carry no skill selection. The
  field is pruned on apply; skills that were only enabled at image level stop being
  delivered until an agent selects them.
- **Changed: `Agent.spec.skills` is a plain list.** It used to be a wrapper object
  (`skills: {items: […]}`), where an absent value meant "inherit the image". Inheriting
  has nothing to inherit from now: **absent or empty = no skills**.
- **New: `AGENT_TOOLS` is enforced.** The operator has always passed the agent's
  `spec.enabledTools` to the pod, and nothing read it — every agent effectively had
  every tool its image provided. The pi runtime's `ainsel-tools` extension now narrows
  the declared tool set to that selection, blocks any other tool call, and withholds
  catalog binaries the agent was not given from the shell.

**Upgrade order.** Existing `Agent` objects keep the wrapper shape until the one-time
rewrite turns it into a list, which has to run *after* the new CRDs are applied — see
[Migrating the skills wrapper to a list](#migrating-the-skills-wrapper-to-a-list).
The chart does it for you as a `post-install,post-upgrade` hook Job
(`migrations.skillsShape`, enabled by default). Until it has, the hub and the operator
read the wrapper as the same list, so agents keep their skills throughout.

**The API rejects the old shape with a pointer.** A create or update whose `skills` is an
object gets `400 skills must be a list of skill ids; the {items: [...]} wrapper was removed -
see docs/upgrade-guide.md` instead of the decoder's Go type name, so a client that still sends
the wrapper is told what to send.

**Review each agent's tool grant before upgrading.** A non-empty `enabledTools` list used to
be cosmetic; from now on it is a hard limit. An agent that lists tools but omits one it relies
on at runtime (often `bash`, which is how catalog binaries get called) will lose that
capability. An empty list is no longer the way to keep everything: it grants nothing, and the
`migrations.enabledTools` hook Job fills it with the agent's current set instead — see
[Granting tools explicitly](#granting-tools-explicitly-empty-enabledtools).

**API and console.** `enabledSkills` is gone from every agent-image request and response
(an old client that still sends it is accepted and the field ignored). Skill assignment
endpoints address agents: `PUT`/`DELETE /api/v1/skills/{id}/assignments/{agentName}`, and
the delete-conflict referrers are `{"agentName", "agentId"}` instead of
`{"agentImageName", "agentImageId"}`. In the console the image's Tools tab is now clearly
the catalog, and each agent's Tools and Skills sections edit that agent's own selection.

#### `next-task` long-poll removed

- **Removed: `GET /api/internal/agents/{name}/next-task`.** Per-task Job
  runtimes fetch their task by id (`.../tasks/{id}`) and never called it; it
  only served runtime images predating #359, which now get 404. Point such an
  agent's `spec.imageRef` at a current `AgentImage`.
- **Removed: `TASK_CLAIM_TIMEOUT_SECONDS` and the stale-claim reaper.** Nothing
  claims any more, so there is nothing to reap. Drop the variable from
  `hub.extraEnv`; the hub ignores it. Migration `0035` returns any row still
  `claimed` at upgrade to `pending` (or `failed` if its last attempt is spent).
- **Agent pause removed.** It was withheld only at `next-task`, which is gone;
  the per-task Job path never read `spec.pause`. See the next section for the
  removal and its replacement.

#### Agent pause API removed (breaking)

- **Removed: `POST`/`DELETE /api/v1/agents/{name}/pause`.** The routes answer
  `405` and `404`. Pause was already not enforced — dispatch never read it — so
  this removes no behaviour that worked.
- **Removed CRD fields: `spec.pause` and `status.paused`.** GitOps manifests
  that still set `spec.pause` are rejected by strict field validation, or have
  the field pruned by `kubectl apply`. Delete it from your manifests.
- **Removed API fields: `paused` and `pausedUntil`** on agent responses. A
  request body that still sends them is accepted and ignored, so old clients
  keep working; nothing they send can stop an agent.
- **Use `replicas: 0`** (console: an agent's runtime settings) to stop an
  agent's dispatch. Tasks stay queued and drain in id order when the cap goes
  back up; the agent's queue depth shows the backlog. The console no longer
  shows a *Paused* tag or a Pause button. See
  [#249](https://github.com/ainsel-project/ainsel/issues/249).

#### Legacy metric aliases removed

`GET /api/v1/metrics/{summary,timeseries,agents}` are gone and answer `404`.
They existed only for the deployed frontend bundle predating the dashboard
rewrite; every shipped frontend since uses the canonical
`/api/v1/observability/metrics/...` paths. Custom dashboards calling the old
paths must switch to the canonical ones.

### Upgrading to v0.2

- **Job-per-task execution model.** Task execution moved to one-shot
  Kubernetes Jobs (one Job per task, single execution model). Agent runtimes
  must talk to the internal task routes
  (`/api/internal/agents/{name}/tasks/{id}`,
  `.../tasks/{id}/ack`, `.../tasks/{id}/nack`) — true for every runtime image
  built after that change.
- **Removed: legacy agent task route aliases.** The
  `/api/v1/agents/{name}/next-task`, `.../tasks/{id}/ack`, and
  `.../tasks/{id}/nack` aliases (leftovers of the resident-agent era) are
  removed and now return 404. If a per-task Job pod reports 404 on task
  traffic, it is running a stale runtime image — point the agent's
  `spec.imageRef` at a current `AgentImage` (a runtime image built after #359).

**The chart no longer bundles Qdrant.** Agent memory is now a bring-your-own
external service: you run your own [mem0](https://github.com/mem0ai/mem0)
instance (mem0 Cloud or self-hosted, with its own vector store) and point
agents at it via `MEM0_API_URL` — the chart does not deploy it (see
[`docs/adding-memory.md`](adding-memory.md)). On `helm upgrade`:

1. The bundled `qdrant` StatefulSet, its Service, and the `qdrant`
   NetworkPolicy are removed. Any `qdrant:` keys left in your values file
   become inert no-ops and can be deleted.
2. The StatefulSet's PVC is **not** release-owned and is left behind. If you
   believe you need the data in it, export it *before* upgrading; otherwise
   delete the orphaned PVC afterwards:

   ```bash
   kubectl delete pvc data-qdrant-0 -n <namespace>
   ```

3. Agent egress to `qdrant:6333` is no longer granted by the `agent-egress`
   policy. If you run a private Qdrant in-cluster, add your own additive
   egress and ingress policies (see
   [docs/network-policies.md](network-policies.md) for the out-of-band
   pattern).

### Upgrading to v0.1

No breaking changes.
