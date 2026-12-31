# Network Policies

AInsel ships a default-deny network posture for its own namespace. This document inventories every policy the Helm chart creates, explains how enforcement works, and gives rules for extending the policy set when you add components the chart does not manage.

## Default Posture

Network policies are controlled by a single flag in `chart/values.yaml`:

```yaml
networkPolicy:
  enabled: true          # default: true
  ingressNamespace: ingress-nginx
```

With `enabled: true` (the default) the chart installs:

1. **`default-deny-ingress`** — denies all ingress to every pod in the namespace. Nothing receives inbound traffic unless an allow rule exists.
2. **Per-component ingress policies** — explicit allows for each chart-managed workload (see inventory below).
3. **`agent-egress`** — locks down agent pod egress to a known set of destinations (see [Security Hardening](security-hardening.md) for the rationale). With `agentEgress.proxy.enabled`, the open 443/TCP rule is replaced by "the egress proxy only" and the `egress-proxy` policy is added (see [Domain-Filtered HTTPS Egress](#domain-filtered-https-egress-agentegressproxy)).

There is **no egress restriction** on non-agent components (hub, frontend, mcp, connectors). This is deliberate: hub must reach MCP servers declared in AgentImages, and those URLs can point at arbitrary in-cluster or external endpoints. See [Known gaps](#known-gaps).

## Enforcement Requirements

NetworkPolicy resources only have an effect if the cluster's network stack enforces them.

| Cluster type | Enforcement |
|---|---|
| **k3s (default install)** | Enforced. k3s ships a built-in network policy controller that is enabled by default and works with all flannel backends, including `wireguard-native`. It is only turned off if the server was started with `--disable-network-policy`. |
| **k3s with `--disable-network-policy`** | Not enforced. Install Calico or Cilium instead (see below). |
| **Cilium / Calico / Weave / kube-router (with policy)** | Enforced. |
| **Plain flannel on upstream Kubernetes** | Not enforced. |

To check a k3s server's flags:

```bash
grep -A20 'ExecStart=' /etc/systemd/system/k3s.service | grep -i network-policy
```

If the flag is absent, the built-in controller is active.

> **Warning:** when policies are not enforced, `networkPolicy.enabled: true` still creates all NetworkPolicy resources — but they have no effect. That gives a false sense of security. Verify enforcement on a fresh install before relying on the posture (see [Verifying enforcement](#verifying-enforcement)).

## Policy Inventory (Chart-Managed)

All policies live in the release namespace (`.Values.namespace`).

| Policy | Applies to (podSelector) | Direction | Allows |
|---|---|---|---|
| `default-deny-ingress` | all pods | Ingress | nothing (baseline deny) |
| `hub` | `component: hub` | Ingress | `frontend` pods, `mcp` pods, agent pods (`component: agents`), webhook connector pods (`managed-by: connector-operator`), pods in `networkPolicy.ingressNamespace` (browser API traffic) — all on `hub.port`; metrics port open for scraping |
| `frontend` | `component: frontend` | Ingress | any source, port 80 (served through the ingress controller) |
| `mcp` | `component: mcp` | Ingress | any source, port 8080 |
| `postgres` | `component: postgres` | Ingress | `hub` only, port 5432 |
| `agent-egress` | `component: agents` | Egress | hub (8080), DNS (53, scoped to the DNS pods labelled `networkPolicy.dnsPodSelector` in `networkPolicy.dnsServerNamespace`), and — with the egress proxy off, the default — any destination on 443/TCP (LLM APIs). With `agentEgress.proxy.enabled` there is no 443 rule: agents reach only the proxy on its port (issue #356) |
| `egress-proxy` | `component: agent-egress-proxy` | Ingress + Egress | only with `agentEgress.proxy.enabled`: the proxy pod itself gets 443/TCP to any destination plus scoped DNS, and an Ingress allow for its proxy port from agent pods only (default-deny-ingress selects the proxy too, and NetworkPolicy is enforced on both ends, so the agent-side egress rule alone would leave agent -> proxy dropped). It is the only pod with open 443; each agent's effective allow-list decides what actually gets tunneled. It may also reach the hub on the hub port, to read those lists |
| `agent-metrics` | `managed-by: agent-operator` | Ingress | any source, named port `metrics` (Prometheus scrapes of `agent_tokens_used_total` etc.; selector matches the `ainsel-agents` PodMonitor) |
| `connectors-webhook-ingress` | `managed-by: connector-operator` | Ingress | ingress controller's namespace (external webhooks) plus any peers listed in `networkPolicy.connectorWebhookSources`, port `http` |
| `acme-http01-solver` | `acme.cert-manager.io/http01-solver: true` | Ingress | ingress controller's namespace, so Let's Encrypt HTTP-01 challenges succeed under default-deny. Toggle with `networkPolicy.allowAcmeSolver` (default true). |

Notes:

- `networkPolicy.ingressNamespace` must match the namespace of the ingress controller that serves the hub UI, otherwise browser API traffic is denied under default-deny.
- Policies are **additive**: an allow rule from *any* NetworkPolicy selecting a pod permits the traffic. Extensions never need to modify chart-managed policies.

### Agent pod selectors

Chart-managed policies select agent pods with
`app.kubernetes.io/component: agents` — the semantic identity label ("this pod
*is* an agent"). It stays precise even if the agent-operator later manages
other workload types, which would carry their own `component` value; selecting
by provenance (`managed-by: agent-operator`) instead would grant agent
privileges to any future operator-managed pod.

**Migration prerequisite:** every agent pod must carry the label. Deployments
created by operator versions before the label existed are reconciled by the
operator's preserve-selector fix, which keeps their immutable selector but
updates the pod template so rolled-out pods gain `component: agents`. Deploy
this chart only after that operator version has reconciled all agents —
otherwise pods without the label are isolated (ingress) or lose their egress
lockdown. Verify with:

```bash
kubectl get pods -n <ns> -l app.kubernetes.io/managed-by=agent-operator \
  -o json | jq -r '.items[] | select((.metadata.labels["app.kubernetes.io/component"]//"") != "agents") | .metadata.name'
# must print nothing
```

## Domain-Filtered HTTPS Egress (`agentEgress.proxy`)

Plain NetworkPolicy filters by IP, not hostname, so "only github.com and the npm
registry, nothing else" is not expressible below layer 4 on clusters without an
FQDN-aware CNI (k3s's built-in controller is the common case). With
`agentEgress.proxy.enabled` the chart closes that gap above layer 4 (issue #356):

- The egress proxy (Deployment `agent-egress-proxy`, image `ainsel-egress-proxy`,
  port 3128) becomes the only pod with open 443 egress (policy `egress-proxy`).
  That policy also carries the proxy's own Ingress allow (proxy port from
  `component: agents` pods only): `default-deny-ingress` selects every pod in
  the namespace and NetworkPolicy is enforced on both ends, so the agent-side
  egress rule does not open the path on its own. The proxy may also reach the
  hub on the hub port, and the `hub` policy admits it there.
- `agent-egress` drops the open 443 rule; agents may reach only the proxy,
  hub and scoped DNS — they cannot dial an external proxy either.
- The proxy tunnels `CONNECT` only to port 443, and only to hosts the calling
  agent's **effective allow-list** covers (issue #478, see
  [Egress allow-lists](#egress-allow-lists-platform-group-agent) below). It
  resolves and dials the CONNECT host itself. Plain (non-CONNECT) requests are
  refused, so a client cannot pick a destination the proxy did not check.
- The operator injects `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY` (plus lowercase
  variants) into agent containers and MCP sidecars. The proxy URL carries the
  agent's own hub token as its password
  (`http://agent:$(AINSEL_AGENT_TOKEN)@agent-egress-proxy…:3128`; Kubernetes
  expands the reference, so the pod spec never holds the token). Sidecars
  without an `mcpPath` hold no agent token, so they get the bare URL and the
  proxy refuses their tunnels with 407. These names are
  platform-enforced: `AgentImage` env and `Agent.spec.env` entries for them are
  overridden, so no image can undo the policy.

**Tools that ignore the proxy fail closed.** Anything that dials directly loses
connectivity once the open 443 rule is gone — that is the intended enforcement,
but it is the main support driver when enabling the proxy. Known offenders:

| Tool | Behaviour |
|---|---|
| Node's built-in `fetch`/undici (affects pi's own LLM calls unless the runtime uses a proxy-aware dispatcher) | ignores `HTTPS_PROXY` — **verify the agent runtime end-to-end before enabling the proxy** |
| `docker`/`podman` daemon pulls | daemon-side config, not the pod env |
| `git` over `ssh://` (port 22) | already blocked today (egress is 443-only); use `https://` remotes |
| clients upgrading to HTTP/3 (QUIC, UDP 443) | denied by design — the egress rules are TCP-only, so no UDP 443 bypass |

`curl`, `wget`, `git` (https), Go's `net/http`, Python `requests`/`urllib` and
npm honor the proxy variables.

### Egress allow-lists (platform, group, agent)

The lists are hub data, edited in the console (Settings → Egress, the group
page, the agent's Egress section), through the API
(`/api/v1/egress/platform`, `/api/v1/groups/{id}/egress`,
`/api/v1/agents/{name}/egress`) or the matching MCP tools
(`get_/update_platform_egress`, `get_/update_group_egress`,
`get_/update_agent_egress`). The chart holds none.

- **Empty allows everything at that level.** An agent with no list of its own,
  in a group with no list, on a platform with no list, may reach any HTTPS host.
- **A level can only narrow the levels above it.** The effective list is the
  intersection of the levels that restrict anything. The group level is the
  union of the agent's groups' lists, and one group with an empty list makes
  the whole group level allow everything.
- **A domain covers its subdomains.** `github.com` allows `api.github.com`;
  there is no exact-match form. Entries are host names only — no scheme, port,
  path, wildcard or IP. Presets (`github`, `npm`, `goproxy`, `pypi`, `crates`)
  are named domain sets; the platform GET lists what each one contains.
- **The agent page shows the effective result**, which is exactly what the
  proxy enforces: the hub computes it once (`egress.Combine` in shared/api) for
  the console, the API, MCP and the proxy.
- **Changes reach a running task within 30 seconds** — the proxy caches each
  agent's policy that long — and every later task at once.
- **Every change is audited** as `egress_allow_list_changed` (target
  `platform`, `group:<id>` or `agent:<name>`); the hub log line of the same
  name carries the lists before and after.

How the proxy knows the agent: each agent logs in with its own hub token
(issue #458), and the proxy shows that token to the hub's
`/api/internal/agents/<name>/egress` route, which answers only to the agent's
own token. The proxy holds no credential of its own, and an agent that reads
its token learns nothing beyond what it may already reach. **The proxy fails
closed:** an unknown token gets 407, and when the hub cannot answer every
tunnel is refused with 503.

Blocked attempts are logged by the proxy as JSON with the agent's name:

```bash
kubectl -n <ns> logs deploy/agent-egress-proxy | grep '"egress denied"'
# {"level":"WARN","msg":"egress denied","agent":"reviewer","host":"pypi.org"}
```

**In-cluster HTTPS LLM endpoints** (e.g. ollama behind TLS on 443) work today
via the open rule and break under the proxy unless added to
`agentEgress.proxy.noProxy` **and** given a matching `agentEgress.proxy.extraEgress`
rule — `NO_PROXY` alone only makes clients skip the proxy, the NetworkPolicy
still has to allow the direct path. Plain-HTTP in-cluster LLMs on non-443 ports
are already blocked today; the proxy does not regress that, and does not fix it
either.

## Traffic Flows That Cross Policy Boundaries

These are the flows that break most often when a policy is missing:

| Flow | Why it exists | Allowed by |
|---|---|---|
| browser → ingress → hub | UI API calls | chart `hub` policy (ingressNamespace) |
| agent → hub | token validation, API | chart `hub` + `agent-egress` |
| connector → hub | webhook receivers publish accepted webhooks (`POST /api/internal/events`) | chart `hub` policy (connector pods); connectors have no egress restriction |
| external → connector | webhook delivery through the ingress controller | chart `connectors-webhook-ingress` (ingressNamespace) |
| in-cluster producer → connector | e.g. a Forgejo in the cluster delivering directly via the `*-webhook` service | chart `connectors-webhook-ingress` (`connectorWebhookSources`) |
| Prometheus → agent pods | scraping `agent_tokens_used_total` and other runner metrics | chart `agent-metrics` policy (named port `metrics`) |
| **hub → MCP servers** | "Refresh MCP Tools" on AgentImages calls every configured MCP server directly from hub to discover tools; the mcp gateway proxies MCP traffic | **not covered by the chart** for in-cluster servers outside the release — see below |
| agent → MCP servers | tools declared in the AgentImage | chart `agent-egress` covers 443/TCP; in-cluster servers on other ports need extension policies |

## Adding an MCP Server (Checklist)

MCP servers referenced by AgentImages (the `mcpServers` list) are reached from two consumers:

1. **hub** — during tool discovery ("Refresh MCP Tools") and when the hub MCP registry proxies a server.
2. **agent pods** — at runtime, when agents call the tools.

What you have to configure depends on where the server runs:

| MCP server location | hub | agent pods |
|---|---|---|
| External, HTTPS (port 443) | nothing — hub egress is unrestricted | nothing with the egress proxy off (`agent-egress` allows 443/TCP); with `agentEgress.proxy.enabled` the server's host must be on the agent's effective egress allow-list |
| External, plain HTTP | nothing | additive egress policy needed (prefer HTTPS instead) |
| In-cluster, other namespace or out-of-band | ingress allow on the server | ingress allow on the server **+** additive egress policy (unless port 443) |
| In-cluster, same namespace | ingress allow on the server | ingress allow on the server **+** additive egress policy (unless port 443) |

If the MCP server runs **outside** the AInsel release (a separate namespace or an out-of-band deployment like a mem0 stack), the chart cannot create its ingress policy. You must add one, allowing both consumers:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: my-mcp-ingress
  namespace: <namespace of the MCP server>
spec:
  podSelector:
    matchLabels: { ... }        # the MCP server pods
  policyTypes: [Ingress]
  ingress:
    # hub: tool discovery + registry proxy
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: <ainsel namespace>
          podSelector:
            matchLabels:
              app.kubernetes.io/component: hub
      ports: [{port: 8080}]
    # agents: runtime tool calls
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: <ainsel namespace>
          podSelector:
            matchLabels:
              app.kubernetes.io/component: agents
      ports: [{port: 8080}]
```

Cross-namespace rules need both `namespaceSelector` and `podSelector` in the same `from` entry — a `namespaceSelector` alone would allow every pod in that namespace.

If agents reach the server in a different namespace, also extend **agent egress**: `agent-egress` only permits 443/TCP outbound, so a plain-HTTP in-cluster server needs an additive egress policy selecting `component: agents`.

### Label caveat for agent pods

The chart selects agent pods by `app.kubernetes.io/component: agents` (see
[Agent pod selectors](#agent-pod-selectors)). Extension policies that target
agent pods should use the same label. Pods only lack it while a pre-label
Deployment has not yet been reconciled/rolled by an operator that adds it —
see the migration prerequisite above.

## Integrating External Services

Services that live outside the AInsel namespace but talk to the platform:

| Service | Direction | What to configure |
|---|---|---|
| **Prometheus / metrics scraping** | external → hub | Nothing for hub: the chart opens `hub.metricsPort` (default 9090) to any source under the `hub` policy. Scrape via the hub Service. Components without such an open metrics port (operators, connectors) are unreachable under default-deny and need an additive ingress policy from the monitoring namespace. |
| **Ingress controller** | external → hub, frontend, mcp | Set `networkPolicy.ingressNamespace` to the namespace of the ingress controller that serves the hub. A second controller in a different namespace needs an additive policy. |
| **Auth proxies** (Authelia, oauth2-proxy, ...) | ingress controller or proxy → hub | If the proxy runs as a pod in its own namespace rather than a sidecar of the ingress controller, add an ingress allow for its namespace/pods to the target service. |
| **Webhook sources** (Forgejo, GitHub, ...) | external → connector webhook receivers | Covered by the chart's `connectors-webhook-ingress` policy, which allows `networkPolicy.ingressNamespace` to reach connector pods (`managed-by: connector-operator`). For an in-cluster producer that delivers webhooks directly (bypassing the ingress controller), add its namespace/pods to `networkPolicy.connectorWebhookSources`. The reverse direction (connector → hub publish) is covered by the chart's `hub` policy. |
| **External MCP / LLM APIs** | hub, agents → external | Nothing for HTTPS endpoints (see checklist above). |

## Temporarily Relaxing Policies (Dev/Testing)

To make the namespace quickly accessible while trying something out, pick the smallest relaxation that works. All options are reversible.

**Option 1 — temporary allow-all (recommended).** Additive policies are a union, so a single allow-all policy overrides both default-deny and the agent egress lockdown without touching anything the chart manages. It survives `helm upgrade`; delete it when done:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: tmp-allow-all
  namespace: <ainsel namespace>
spec:
  podSelector: {}
  policyTypes: [Ingress, Egress]
  ingress:
    - {}   # empty rule = all sources, all ports
  egress:
    - {}
```

```bash
kubectl delete networkpolicy tmp-allow-all -n <ainsel namespace>
```

**Option 2 — remove only default-deny.** Pods that have no policy of their own become fully reachable inbound; the component allow rules and the agent egress lockdown stay in place. Useful when a new experimental service must receive traffic:

```bash
kubectl delete networkpolicy default-deny-ingress -n <ainsel namespace>
# restore with: helm upgrade ...
```

**Option 3 — full off switch.** Set `networkPolicy.enabled: false` and run `helm upgrade`. Removes the entire chart policy set, including the agent egress lockdown. Re-enable by setting it back to `true`.

> Note: on a cluster that does not enforce NetworkPolicy at all (see [Enforcement Requirements](#enforcement-requirements)), these relaxations change nothing — and neither did the original restrictions.

## Known Gaps

- **No egress lockdown for hub / mcp / connectors.** hub intentionally needs open egress because AgentImages can declare MCP servers at arbitrary external URLs. FQDN-scoped egress for agents is available behind `agentEgress.proxy.enabled` (issue #356, Squid allow-list); a Cilium `toFQDNs` mode and per-agent allow-lists remain possible follow-ups on the same values shape.
- **`frontend` and `mcp` ingress is open to any source** on their serving port; they are expected to sit behind an ingress controller with its own access controls (e.g. an auth proxy).
- **Metrics ports** on hub are open for scraping without source restriction.

## Verifying Enforcement

Test a flow from the exact network namespace of the client pod using an ephemeral debug container:

```bash
kubectl -n <ns> debug <client-pod> \
  --image=<any image with curl> --target=<container> \
  -- sh -c 'curl -s -m 8 -o /dev/null -w "%{http_code}\n" http://<target-svc>:<port>/'
```

Interpretation:

- Connection fails immediately (curl rc=7, connection reset) while the same call succeeds from a pod that is allowed → a NetworkPolicy is denying the traffic.
- The call hangs until timeout → check firewalls/routing outside the cluster; NetworkPolicy denials on k3s's built-in controller typically reject rather than drop.

Compare against a control source that you know is allowed to rule out the server itself being down.

## Troubleshooting Checklist

Symptoms of a missing allow rule:

- **Refresh MCP Tools** in the UI shows warnings for in-cluster servers, or newly added servers never populate tools.
- Agents fail to call an MCP tool that works from other clients.
- Webhook connectors receive no events (ingress controller → connector denied).
- In-cluster webhook deliveries fail with `connect: connection refused` to a `*-webhook` service (producer → connector denied; add the producer to `networkPolicy.connectorWebhookSources`).
- Webhook deliveries are answered `500 publish failed` although signatures validate (connector → hub publish denied).
- UI requests fail with 502/504 at the ingress while hub is up (`ingressNamespace` mismatch).
- Agents stop claiming tasks and their poll loop logs `connection refused` against hub (agent pods not matched by the chart policies; verify the pods carry `component: agents` — see [Agent pod selectors](#agent-pod-selectors)).

Fix: identify the client pod's labels and the target pod's labels, then add an additive NetworkPolicy granting ingress to the target (and egress on the client side if the client is an agent).
