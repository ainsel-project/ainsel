# Security Hardening

This document describes the security hardening applied to AInsel agent pods, the threat model it addresses, and what is not yet covered.

## What Is Hardened

### Pod-Level SecurityContext

Agent pods run with the following pod-level security settings (when `spec.runtime.securityHardened` is `true`, the default):

| Field | Value | Purpose |
|---|---|---|
| `runAsNonRoot` | `true` | Prevents containers from running as UID 0 |
| `runAsUser` | `1000` | All containers run as the `agent` user |
| `runAsGroup` | `1000` | All containers use GID 1000 |
| `fsGroup` | `1000` | Mounted volumes are group-owned by GID 1000 |
| `seccompProfile.type` | `RuntimeDefault` | Applies the container runtime's default seccomp profile |

### Container-Level SecurityContext

The `agent` container and the `setup-pi-models` init container run with:

| Field | Value | Purpose |
|---|---|---|
| `allowPrivilegeEscalation` | `false` | Prevents gaining more privileges than the parent process |
| `readOnlyRootFilesystem` | `true` | Prevents writes to the container image filesystem |
| `capabilities.drop` | `[ALL]` | Drops all Linux capabilities |

### Writable Volumes

With `readOnlyRootFilesystem: true`, the following `emptyDir` volumes provide writable scratch space:

- `/workspace` — agent working directory for code checkouts
- `/home/agent/.pi/agent` — Pi runtime session data, models.json, skills
- `/tmp` — temporary files for shell tools, git, etc.

### NetworkPolicy Egress Rules

When `networkPolicy.enabled: true` (the default), agent pods are restricted to egress traffic only to:

| Destination | Port | Purpose |
|---|---|---|
| Hub backend | 8080 | Agent token validation, API calls |
| DNS pods (`networkPolicy.dnsPodSelector` in `networkPolicy.dnsServerNamespace`) | 53 (UDP/TCP) | Name resolution |
| Any (HTTPS) | 443/TCP | LLM API endpoints (see caveat below) — **not** with `agentEgress.proxy.enabled`, which replaces this row with the allow-listing egress proxy ([#356](https://github.com/ainsel-project/ainsel/issues/356)) |

Ingress to agent pods is denied by the namespace-wide default-deny policy.

### Agent Tokens

Every agent has a hub credential of its own ([#458](https://github.com/ainsel-project/ainsel/issues/458)).
The agent-operator mints a random token per Agent into the Secret
`agent-<name>-hub-token` (label `ainsel.dev/agent-hub-token: <name>`, owned by
the Agent, so it is deleted with it). The runtime container and the MCP
sidecars of that agent get it as `AINSEL_AGENT_TOKEN` through a
`secretKeyRef`; it never appears as a literal in the pod spec.

The hub reads the calling agent from the token, not from what the request
says. With an agent token:

| Route | What the token binds |
|---|---|
| `/api/internal/agents/<name>/…` (task fetch, ack, nack, sign-in) | `<name>` must be the token's agent, else 403 |
| `/api/internal/task-logs`, `/api/internal/task-messages` | `agentName` in the body must be the token's agent (filled in when empty), else 403 |
| `/api/internal/chat/sessions…` (chat sidecar) | only the token agent's sessions are listed; another agent's session answers 404 |
| `/api/internal/agent-mcp`, `/api/internal/plugins/<id>/agent-mcp` | the bearer is the token; `X-Ainsel-Agent`, if sent, must match, else 403. Plugins receive the verified agent, so per-agent plugin data (such as an agent's memories) is reachable by that agent only |

Before agent tokens, every agent held the same shared internal secret and
stated its own name, so any agent could act as any other. The shared secret
is still accepted on these routes by default, so agent images whose runner
predates agent tokens keep working. Set `auth.requireAgentTokens: true` once
every agent runs a current image: the routes above then refuse the shared
secret.

**Rotating** an agent's token: delete its Secret. The operator mints a new
one on the next reconcile and the pod template's secret hash rolls a
long-running agent onto it. The hub trusts a verified token for up to 30
seconds without reading the Secret again, so the old token stops working
within that window.

**Not covered yet:** the agent's pods still receive the shared internal
secret as `HUB_INTERNAL_VALIDATE_SECRET`, which other internal routes
(event ingest, plugin routes) accept. Removing it from agent pods is the next
step of #458. An agent can also read its own token, as it can read its other
credentials ([#467](https://github.com/ainsel-project/ainsel/issues/467)); the
token only ever grants that agent's own rights.

## Threat Model

These controls protect against:

- **Container escape:** Dropping all capabilities, preventing privilege escalation, and running as non-root reduce the attack surface for kernel exploits and container breakout.
- **Filesystem tampering:** A read-only root filesystem prevents an attacker (or a confused agent) from modifying binaries, configs, or dropping malicious payloads into the container image layer.
- **Lateral movement:** NetworkPolicy egress rules restrict agent pods to only the services they need. A compromised agent cannot freely scan or attack other pods in the cluster.
- **Seccomp filtering:** The default seccomp profile blocks dangerous syscalls (e.g. `mount`, `reboot`, `ptrace`) that are not needed by the agent runtime.

## Verifying a Release Image Signature

Release images are built with SBOM and SLSA provenance attestations and signed
keyless with cosign. Before installing an image, verify the signature for its
immutable digest rather than a mutable tag. The normal push-to-`main` release
path uses this certificate identity and Sigstore OIDC issuer:

```text
https://github.com/ainsel-project/ainsel/.github/workflows/release.yml@refs/heads/main
https://token.actions.githubusercontent.com
```

Replace `<digest-from-release>` with the full digest reported for the image,
then run:

```bash
cosign verify \
  --certificate-identity 'https://github.com/ainsel-project/ainsel/.github/workflows/release.yml@refs/heads/main' \
  --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' \
  'ghcr.io/ainsel-project/ainsel-hub-backend@sha256:<digest-from-release>'
```

The command must succeed before the image is installed or deployed. An
unexpected identity, issuer, or digest makes verification fail.

## What Is NOT Covered Yet

The following are not part of this initial hardening:

- **FQDN-based egress filtering:** The default 443/TCP egress rule is broad by necessity — agents must reach external LLM APIs (ollama.com, opencode.ai, aliyuncs.com, api.openai.com, api.anthropic.com, generativelanguage.googleapis.com, custom providers) over HTTPS. Standard Kubernetes NetworkPolicy cannot express FQDN-based rules. An opt-in in-cluster egress proxy enforces domain allow-lists per platform, group and agent (`agentEgress.proxy.enabled`, [#356](https://github.com/ainsel-project/ainsel/issues/356), [#478](https://github.com/ainsel-project/ainsel/issues/478), see [network-policies.md](network-policies.md#domain-filtered-https-egress-agentegressproxy)); a Cilium `toFQDNs` mode remains open.
- **Per-request audit logging:** Network flows are not logged per-request today.
- **TLS inspection:** Egress TLS traffic is not inspected or intercepted.
- **Secret isolation from agent-visible scope:** Agent pods can read their own API key secrets. Further isolation (e.g. short-lived tokens, secret injection via sidecar) is deferred.
- **Sidecar container hardening:** Pod-level `runAsNonRoot`/`runAsUser: 1000` applies to all containers in the pod, including sidecars. Sidecar images (AgentImage-declared sidecars and the auto-injected `chat` sidecar) **must** already run as non-root UID 1000 or agent pods will fail to start. Container-level hardening (`readOnlyRootFilesystem`, `drop ALL`) is not applied to sidecars because their images are not under this repo's guaranteed control.

## How to Opt Out

Set `spec.runtime.securityHardened: false` on an `Agent` CR to disable pod and container security hardening for that specific agent:

```yaml
apiVersion: ainsel.dev/v1alpha1
kind: Agent
metadata:
  name: my-agent
spec:
  runtime:
    securityHardened: false
  # ...
```

When `securityHardened` is `false`:
- Pod `securityContext` is limited to `fsGroup: 1000` only (no `runAsNonRoot`, `runAsUser`, `runAsGroup`, or `seccompProfile`)
- No container-level `securityContext` is set on the agent or init containers
- No `/tmp` emptyDir volume is added
- The init container retains `chown` commands for backward compatibility

The default (when the field is `nil` or omitted) is `true` — hardening is enabled.

## CNI Requirement

**NetworkPolicy enforcement requires a network stack that enforces it.** Most CNI plugins do (Cilium, Calico, Weave, kube-router with policy). On k3s the situation is better than commonly assumed: k3s ships a **built-in network policy controller that is enabled by default** and works with all flannel backends, including `wireguard-native`. It is only disabled if the server runs with `--disable-network-policy`.

If your k3s cluster was installed with that flag (or you run plain flannel on upstream Kubernetes), install a policy-capable CNI instead:

```bash
# k3s with Calico
k3s install --flannel-backend=none --cluster-cidr=192.168.0.0/16
# Then install Calico per https://docs.tigera.io/calico/latest/getting-started/kubernetes/k3s/quickstart

# k3s with Cilium
k3s install --flannel-backend=none
# Then install Cilium per https://docs.cilium.io/en/stable/installation/k3s/
```

Without enforcement, enabling `networkPolicy.enabled: true` creates the NetworkPolicy resources but they have no effect — giving a false sense of security. See [Network Policies](network-policies.md) for the full policy inventory and how to verify enforcement.

## Sidecar Non-Root Constraint

Pod-level `runAsNonRoot: true` and `runAsUser: 1000` apply to **every** container in the agent pod, including:

- The `agent` container
- The `setup-pi-models` init container
- Any AgentImage-declared sidecar containers
- The auto-injected `chat` sidecar (when `CHAT_MCP_IMAGE` is configured)

All sidecar images **must** be able to run as UID 1000. If a sidecar image runs as root or a different UID, the pod will fail to start with a `RunAsNonRoot` or permission error. Use `spec.runtime.securityHardened: false` as an escape hatch while migrating sidecar images.
