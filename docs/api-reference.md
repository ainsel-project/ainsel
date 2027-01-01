# Hub REST API Reference

The hub service (see [`services/hub/`](../services/hub/)) exposes a REST API for managing Ainsel resources. Most endpoints operate on CRDs in the configured Kubernetes namespace; others surface observability data, invocation history, and operator state.

**Base URL:** `/api/v1`
**Ingress:** `https://ainsel.example.com/ainsel/api/v1` — when deployed via the
ainsel-chart, the nginx ingress rewrites `/ainsel/api` to `/api`.

All list endpoints accept the standard pagination query parameters:

| Query | Default | Max | Notes |
|-------|---------|-----|-------|
| `page` | `1` | — | 1-indexed page number; non-numeric values return `400`, values `< 1` are coerced to `1`. |
| `pageSize` | `50` | `200` | Values above the max are clamped down; values `< 1` are coerced to `1`. |

List responses include `total`, `page`, `pageSize`, and `totalPages` alongside the per-collection `items`. The
`/invocations` endpoint keeps its legacy `invocations` key (instead of `items`) for backward
compatibility but otherwise carries the same pagination fields. Pages are ordered deterministically —
by resource name for Kubernetes-backed endpoints, by start time for invocations — so a given `page`
returns the same slice across calls.

A few collections deliberately break that shape, and a client should read the per-endpoint
response rather than assume the envelope: `GET /api/v1/users`, `GET /api/v1/groups` and
`GET /api/v1/mcp-servers` return a bare JSON array; `GET /api/v1/channel-subscriptions` and
`GET /api/v1/groups/{id}/resources` carry `items` with no page fields; `GET /api/v1/events` and
`GET /api/v1/errors` use `events` / `errors` as the collection key with only `total`; the
observability endpoints use `rows`; `GET /api/v1/queue/recent` returns a bare array. The
[`openapi/hub.yaml`](../openapi/hub.yaml) spec is the machine-readable contract and is checked
against the router in CI, so it is authoritative where this prose is general.

### MCP exposure annotations (`x-mcp-tool`, `x-mcp-not-exposed`)

Every operation in [`openapi/hub.yaml`](../openapi/hub.yaml) must declare how the
AInsel MCP server (see [`mcp.md`](mcp.md)) reaches it — one of exactly two keys:

- `x-mcp-tool: <tool_name>` (a name, or a list of names when one route is served
  by several tools, e.g. `get_agent_metrics` / `query_metrics` on
  `GET /api/v1/observability/metrics/query`) — the route has an MCP
  tool. The MCP-side check (`services/mcp/internal/mcp/parity_test.go`) fails if
  a named tool is not registered on `mcp.New(...)`.
- `x-mcp-not-exposed: "<reason>"` — the route deliberately has no tool. The
  reason is free text that says why: a permanent decision ("browser session
  surface", "internal X-Internal-Token surface") or a pointer to the issue that
  will pick the tool up, conventionally `planned in #<issue> (<tool_name>)` once
  the tool name is known. Flip the row to `x-mcp-tool` in the same PR that lands
  the tool.

`services/hub/internal/api/openapi_mcp_marker_test.go` fails any operation that
carries neither key (or both, or a malformed tool name), so a new hub route cannot
silently miss its tool. Method
coverage comes from the spec: the hub registers most routes as path-only
patterns and dispatches methods inside handlers, so the router cannot express
it. See `.agent/skills/development/add-mcp-tool.md` for the workflow.

Successful mutations return `200 OK` (update) or `201 Created` (create) with a JSON body; a successful
`DELETE` returns `204 No Content` with an empty body.

## Managed resources (`managedBy`)

Agents, AgentImages, WebhookConnectors, Personas, Skills, and MCP Servers each carry an
optional `managedBy` field naming the external system that authors them (e.g. `"gitops"`,
`"helm"`, `"plugin"`). Empty or `"user"` means console-managed; **any other value marks the
resource externally managed**:

- Reads (`GET` and list responses) expose `managedBy` verbatim; the console renders such
  resources read-only.
- **Every mutation** of an externally managed resource is refused with `409 Conflict` and
  body `{"error": "<kind> is managed by <manager>"}` — e.g. `"agent is managed by gitops"`.
  This covers updates, deletes, agent-persona writes, image MCP refresh,
  connector secret rotation, and persona rollback. The one caller that passes is the plugin
  a `"plugin-<id>"` value names: a plugin that created a resource stays the only REST caller
  allowed to write it (see below).
- Clients cannot change `managedBy`: it is not part of any update request shape, and the
  stored value is preserved on update — including for the plugin that owns the row. The one
  exception is create, where a plugin-authenticated caller may send `managedBy` on the create
  body of Agents, AgentImages, WebhookConnectors, Personas, and MCP Servers. The only value
  it accepts is the caller's own `"plugin-<plugin id>"`, composed server-side from the
  credential: any other value is a `400`, and a console caller's value is ignored (the row
  stays `"user"`). Skills are the exception to the exception — their create path is always
  console-owned. Beyond the API, `managedBy` is written by external tooling on the CRD-backed
  kinds (`spec.managedBy`, pattern `^[a-z0-9][a-z0-9.-]{0,62}$`) and by direct DB writes or
  the owning subsystem (plugin syncer, seed loader) on the database-backed rows (personas,
  skills, MCP servers).

The bare `"plugin"` value is a different marker: those rows are derived from `Plugin` CRs by
the hub's own syncer and stay read-only for every REST caller, including the plugin they
name. Only the `"plugin-<id>"` stamp carries the named-manager exception.

The point is single authorship: a resource is edited in exactly one place, never from both
the console and an external pipeline.

## Health Check

### GET /health

Liveness/readiness endpoint for Kubernetes probes. It is served **in-cluster
only** — the hub ingress publishes `/api/v1/*` and deliberately does not expose
`/api/internal/*` or `/health`.

```bash
# From inside the cluster
kubectl run curl-test -n ainsel --rm -it --image=curlimages/curl --restart=Never -- \
  curl -s http://hub:8080/health

# Or via port-forward
kubectl port-forward -n ainsel svc/hub 8080:8080 &
curl http://localhost:8080/health
```

**Response:** `200 OK`
```json
{"status": "ok"}
```

For an externally reachable status check, use `GET /api/v1/platform/health`
instead (requires a bearer token).

---

## Agents

The Agents endpoints expose a simplified projection of the `Agent` CRD. The full CRD shape is described in [`crd-reference.md`](crd-reference.md).

### GET /api/v1/agents

List all Agents in the configured namespace, sorted by resource name.

**Query parameters:** `page`, `pageSize` (see top of file), plus:

| Param | Effect |
| --- | --- |
| `search` | Case-insensitive substring match on the agent's display name, resource name and description. Applied server-side **before** pagination, so `total` reflects the filtered set. |
| `groupId` | Restrict to agents whose authz group matches. Intersected with the caller's authz scope: naming a group the caller cannot read yields an empty result, never another group's agents. Ignored when authz is disabled. |

List rows additionally carry `groupId` and `groupName` (the authz group's display
name; `groupName` is absent when the group cannot be resolved — render the id then).
Both are populated on the list endpoint only, and are empty when authz is disabled.

**Response:** `200 OK`
```json
{
  "items": [
    {
      "id": "a-3f9a2b",
      "name": "Code Reviewer",
      "description": "...",
      "imageRef": {"id": "img-claude-coder", "name": "img-claude-coder"},
      "runtime": {"provider": "ollama-cloud"},
      "llm": {"model": "unsloth/gpt-oss-120b-GGUF:F16", "maxTurns": 25, "vision": false},
      "persona": {"inline": "..."},
      "enabledTools": ["read", "edit"],
      "replicas": 2,
      "memory": {"enabled": true, "provider": "example"},
      "status": {"ready": true, "desired": 1, "reason": "JobPerTask"},
      "workingHours": {"timezone": "Europe/Berlin", "days": [1, 2, 3, 4, 5], "start": "09:00", "end": "17:00"},
      "hoursOpen": false,
      "hoursClosesAt": "2026-06-23T15:00:00Z",
      "hoursNextOpenAt": "2026-06-24T07:00:00Z",
      "skills": ["git-review"],
      "mcp": {"servers": [{"name": "github", "url": "https://mcp.github.com/sse", "tokenFromEnv": "GITHUB_TOKEN"}]},
      "env": [{"name": "LOG_LEVEL", "value": "debug"}, {"name": "API_TOKEN", "value": "", "secret": true}],
      "groupId": "g-platform",
      "groupName": "Platform",
      "updatedAt": "2026-06-22T00:05:00Z"
    }
  ],
  "total": 1, "page": 1, "pageSize": 50, "totalPages": 1
}
```

Agents carry an `updatedAt` timestamp (RFC3339) in both list and detail responses. The hub stamps it on every create/update via the `ainsel.dev/updated-at` annotation; for agents that predate the annotation it falls back to the resource creation time.

Agents also carry `managedBy` when externally managed (omitted or `"user"` otherwise) — see [Managed resources](#managed-resources-managedby).

Agents also carry an agent-scoped skill selection in `skills`: a plain list of skill ids from the skill library (`/skills`). It belongs to the agent, not to its image — the image carries no skill defaults. **Absent or empty = no skills.** Every id must exist in the library; unknown ids are rejected with `400`. On `PUT`, sending `"skills": []` clears the selection. A value that is not a list — including the `{"items": […]}` wrapper this field used to take — is rejected with `400` and a message naming the expected shape, not the decoder's Go type.

The same wrapper semantics apply to the agent-scoped MCP selection in `mcp`, with one asymmetry: **requests carry registry names** (`{"servers": ["github"]}`), and the hub resolves each name to its full definition from the MCP registry (`/mcp-servers`, unknown names → `400`) when writing — **responses return the resolved definitions** (`name`, `url`, `tokenFromEnv`). The agent CR holds a snapshot: later registry edits do not rewrite existing agents. Absent `mcp` inherits the referenced image's `mcpServers` (legacy); `{"servers": []}` explicitly connects to none.

Agents scale on `replicas`, the **concurrency cap**: the hub queues work for each agent
and the operator runs it as one Kubernetes Job per task, keeping at most `replicas` task
Jobs in flight (default 1). There is no standing container: an idle agent runs nothing,
and the first queued task of a cap-1 agent starts a fresh pod — one cold start per task
is the price of never stranding a claim. `replicas: 0` stops dispatch: work keeps
queueing but no Job is created. The detail `status` object reports what the operator is
running (`desired` — active task Jobs — with `reason` and `message`); `desired: 0` on a
ready agent is an idle agent, not a failed one.

Agents may also carry their own environment variables in `env`: a list of `{"name", "value", "secret"}` layered **on top of** the referenced image's `env`. Entries whose name matches an image variable override its value (and its `secret` flag); new names are added. Absent `env` means the agent runs on the image's variables alone. Names must be valid environment variable names and unique within the list (`400` otherwise). Values of entries with `secret: true` are never returned — they read back as `""`, matching the image `env` contract — and submitting a secret entry with an empty value on update keeps the stored value.

Agents may carry a weekly `workingHours` window — the hours their people are around — as
`{"timezone", "days", "start", "end"}`: an IANA timezone, cron-numbered weekdays (`0` and
`7` are both Sunday; empty means every day), and `HH:MM` bounds on a 24-hour clock where an
`end` before the `start` is one window closing the next morning. Outside the window the hub
publishes no due-task ids for the agent, and those ids are the only thing the operator
dispatches from — so no task Job is created and no container starts, while its tasks
accumulate as a backlog and go out in id order when the window next opens. Nothing is
exempt, chat included: a message sent at 23:00 to a 09:00–17:00 agent is answered when the
window opens. `workingHours` is absent for an agent with no window, which is any hour.
`hoursOpen` answers the question the schedule raises — may this agent be handed work right
now? — and is `true` for an agent with no window; `hoursClosesAt` is when an open window
ends, `hoursNextOpenAt` when a shut one starts moving again. Both are computed when the
agent is read, so they need no watcher. Requests follow the wrapper convention: an absent
`workingHours` leaves the schedule alone, an empty one (`{}`) removes it. A window the hub
cannot use — a timezone it cannot load, a clock that is not `HH:MM`, bounds that leave no
window at all — is rejected with `400` rather than stored as a schedule that silently
never holds. Like `replicas: 0` this is a hold on delivery, not a stop: an agent whose
window shuts mid-task finishes that task.

### POST /api/v1/agents

Create a new Agent. The hub generates the resource name (`a-<short id>`); the request supplies the human display name.
Plugin-authenticated callers may additionally send `"managedBy": "plugin-<their id>"` to record themselves as the author; see [Managed resources](#managed-resources-managedby).

**Request body:**
```json
{
  "name": "Code Reviewer",
  "description": "...",
  "imageRef": {"name": "img-claude-coder"},
  "llm": {"model": "unsloth/gpt-oss-120b-GGUF:F16", "provider": "ollama-cloud", "maxTurns": 25, "temperature": 0.2, "vision": true},
  "persona": {"text": "You review pull requests. ..."},
  "enabledTools": ["read", "edit"],
  "replicas": 3,
  "memory": {"enabled": true, "provider": "example"},
  "env": [{"name": "LOG_LEVEL", "value": "debug"}],
  "ollamaCloud": {"apiKey": "<consumed-once>"}
}
```

`imageRef.name` is required and must reference an existing `AgentImage` — on a chart install, the built-in `ainsel-standard-pi` ("AInsel Standard (Pi)") is always there. `llm.provider` is required on create and must be one of `ollama-cloud`, `opencode`, `alibaba-cloud`, `openai`, `anthropic`, `google`, `custom` (`400` otherwise, naming the valid ids); on update an empty or absent provider leaves the stored one unchanged, and an unknown one is rejected with `400`. **`enabledTools` is the agent's tool grant, and an empty one grants nothing.** An agent created without it can use **no tools at all** — not everything the image ships. The runtime enforces the list (the operator passes it to the pod as `AGENT_TOOLS`), so a tool a caller expects has to be named here. Names come from the referenced image's capability catalog (`AgentImage.spec.tools[].name`, so an MCP tool is `mcp__<server>__<tool>`); a **server-level** entry `mcp__<server>` grants every tool of that MCP server and is accepted when the server is one the agent effectively has — its own `mcp.servers`, or the image's while the agent pins none. Anything else is rejected with `400 enabledTools not in image: …`, naming the entries. Provider keys are write-only: a key in a provider block is stored in a Secret and never echoed back; responses only show that the block exists, and `keyStored: true` when a key is stored (a block can exist without one: a base URL only, or ChatGPT sign-in). On update, a blank or absent key keeps the stored one, and the blocks of providers the agent no longer uses are kept, so switching back needs no new key.

`persona` takes **either** `id` — a shared persona template from `/api/v1/personas` — **or** `text`, the agent's own instructions. With `text` the hub stores the instructions as a persona owned by the new agent, the same agent-owned persona that [`PUT /api/v1/agents/{name}/persona`](#put-apiv1agentsnamepersona) edits later, so no library entry is needed first. Setting both is a `400`; `text` without persona storage configured is a `503`. If the Agent CR is then refused, the owned persona is deleted again.

| Request block | `llm.provider` | Secret |
|---|---|---|
| `ollamaCloud` | `ollama-cloud` | `<agent>-llm-key` |
| `openCode` | `opencode` | `<agent>-opencode-key` |
| `alibabaCloud` | `alibaba-cloud` | `<agent>-alibaba-key` |
| `openAI` | `openai` | `<agent>-openai-key` |
| `anthropic` | `anthropic` | `<agent>-anthropic-key` |
| `google` | `google` | `<agent>-google-key` |
| `customProvider` (also takes `url`) | `custom` | `<agent>-custom-provider-key` |

`openAI` also takes `authMethod`: `APIKey` (default) or `ChatGPTSignIn` (sign in with a ChatGPT subscription, see [ChatGPT sign-in](#post-apiv1agentsnamechatgpt-sign-in)); responses always carry it. Empty on update leaves it unchanged; any other value is a `400`. `ChatGPTSignIn` together with an `apiKey` in the same request is a `400`, and so is `replicas` above 1 for a sign-in agent (its credential volume serves one run at a time). Storing a key never changes the method. The agent's `status` carries `signInRequired` and `signInReason` (`NotSignedIn`, `SignInExpired`, `SignedIn`) for sign-in agents.

**Response:** `201 Created` with the same shape as `GET /api/v1/agents/{name}`. `400` on validation errors, `500` on Kubernetes failures.

### GET /api/v1/agents/{name}

Fetch one Agent by resource name.

**Response:** `200 OK` (same shape as the list item) or `404 Not Found`.

### PUT /api/v1/agents/{name}

Update an Agent. Body fields are all optional; only fields that are present are applied. When `imageRef` or `enabledTools` changes, the new combination is re-validated against the referenced `AgentImage`: every name must be a catalog tool of that image, or a server-level `mcp__<server>` grant for an MCP server the agent effectively has (the request's own `mcp.servers` when it sends them, otherwise what the agent already pins, otherwise the image's). An update that changes `mcp.servers` retires the server-level entries of the grant it keeps: a `mcp__<server>` whose server the new selection drops names nothing, so it is removed from the grant (and reported in the hub log) rather than rejecting the update — re-add the entry in a later write if the server comes back with the grant still wanted. An entry naming a server the agent never had is still rejected. Sending `"enabledTools": []` is a valid write and leaves the agent with **no tools** — it is a denial, not a reset to "everything".

`skills` **replaces** this agent's skill selection when present: `{"skills": []}` gives it none. Ids are validated against the skill library, unknown ones are rejected with `400`. A non-list value (the old `{"items": […]}` wrapper, a string) is a `400` naming the expected shape; `null` counts as absent, so it leaves the selection alone.

`env` **replaces** this agent's override list when present: `{"env": []}` clears the overrides so the agent runs on the image's variables again. A secret entry submitted with an empty `value` keeps its stored value, so a client that never received the secret can round-trip the list safely.

`llm.vision` is tri-state on update: **omitted means leave unchanged**, so turning image input off requires sending `false` explicitly. When true, the operator advertises `"input": ["text", "image"]` to pi, and screenshots and image attachments reach the model; while false pi sends none, even to a model that can see them. The endpoint is never probed: images sent to a model that cannot see them fail the request. The change lands when the agent's pod next starts (the init container copies `models.json` in at start).

Re-pointing `persona` away from a persona this agent owns deletes that owned persona afterwards: owned personas are invisible to the persona library, so nothing else would reclaim them. The cleanup is best-effort and never fails the request; an owned persona that is itself externally managed (`managedBy`) is deliberately left in place — its manager owns it.

**Response:** `200 OK` with the updated agent, `400` on invalid body, `404` if missing, `409` if the agent is externally managed (`managedBy`), `500` on K8s failures.

### DELETE /api/v1/agents/{name}

Delete an Agent, and reclaim the persona it owned if any (best-effort).

**Response:** `204 No Content`, `404 Not Found`, or `409` if the agent is externally managed (`managedBy`).

### POST /api/v1/agents/{name}/chatgpt-sign-in

Start a ChatGPT sign-in for an agent with `openAI.authMethod: ChatGPTSignIn`. The hub
records a session (10 minutes to start the pod, then another 10 from the moment the link
appears) and sets the annotation `ainsel.dev/chatgpt-sign-in-session`
on the Agent; the operator then runs a short sign-in pod on the agent's credential volume,
once no task is running. The pod posts OpenAI's authorization link, the user signs in, the
browser lands on a `http://127.0.0.1:1455/auth/callback?...` page that does not load, and
the user pastes that address back. The pod exchanges the code and stores the credential
on the volume; tokens never pass through the hub.

**Response:** `201 Created` with the session: `{"id", "state", "authUrl", "error", "expiresAt"}`.
`state` is `waiting_for_pod`, `awaiting_redirect` (the `authUrl` is ready), `exchanging`,
`succeeded`, `failed` (with `error`), `expired` or `cancelled`. `400` if the agent does not
use ChatGPT sign-in, `409` if a sign-in is already in progress, `503` without the hub
database. Gated by `write` on the agent; so are the calls below.

### GET /api/v1/agents/{name}/chatgpt-sign-in

The agent's latest sign-in session (same shape), `404` if there is none. Never includes the
pasted address. A live session whose sign-in pod already ended without reporting (the
operator recorded the session as handled on the Agent) is closed here: `succeeded` if the
operator recorded a sign-in since the session started, otherwise `failed`.

### POST /api/v1/agents/{name}/chatgpt-sign-in/redirect

Body `{"redirectUrl": "http://127.0.0.1:1455/auth/callback?code=...&state=..."}`.
**Response:** `202 Accepted`. `400` unless it is exactly the callback the sign-in pod can use:
`http://127.0.0.1:1455/auth/callback` with a `code`, a `client_id` and the `state` of the link
this session showed (an error from OpenAI, or an address from an earlier attempt, is a `400`
too). The session stays open for another paste. `409` before the authorization link is ready
or once an address was already received, `404` without a live session. The address is handed to the sign-in pod once and then
deleted.

### DELETE /api/v1/agents/{name}/chatgpt-sign-in

Cancel the live sign-in. **Response:** `204 No Content`. Switching the agent to another
auth method or provider (`PUT /api/v1/agents/{name}`) cancels it too and removes the
annotation; the operator stops a sign-in pod that is still running.

Starting a sign-in also writes a token for that session to the Secret
`<agent>-chatgpt-sign-in` (owned by the Agent), which the operator mounts into the
sign-in pod only. The pod uses internal routes behind `X-Internal-Token` **and**
`X-Sign-In-Token` (that session token; `403` without it, since every agent pod has
the internal token):
`POST /api/internal/agents/{name}/chatgpt-sign-in/{session}/auth-url` (`{"url"}`, must start
with `https://auth.openai.com/`), `GET …/redirect` (`204` until pasted, then `200` once,
`410` once the session has ended) and `POST …/result` (`{"ok", "error"}`). The pod retries
a call for about a minute while the hub refuses connections (a restart); only the result
post, which is safe to repeat, is also retried on a timeout or `5xx`. An exchange
that has started is not cancelled and may finish after the session's 10 minutes.

### GET /api/v1/agents/{name}/persona

The agent's persona as the agent sees it: the content plus whether the agent owns it.

**Response:** `200 OK`
```json
{
  "owned": false,
  "ref": "01HX8YTNRD9Q3K5R6Z3SD9TXC7",
  "persona": {
    "id": "01HX8YTNRD9Q3K5R6Z3SD9TXC7",
    "name": "code-reviewer",
    "description": "Reviews pull requests",
    "currentVersion": 3,
    "text": "# Persona\n\nYou review pull requests.",
    "createdAt": "2026-05-20T09:00:00Z",
    "updatedAt": "2026-05-20T10:00:00Z"
  }
}
```

- `owned` — `true` when the referenced persona belongs to this agent, so edits
  here stay private to it. `false` means a shared template: the next
  `PUT` forks a private copy.
- `ref` — the persona id the Agent CR references. Present even when the persona
  no longer exists, which distinguishes a dangling reference (`ref` set,
  `persona` omitted) from an agent with no persona at all (both empty).
- `404 Not Found` if the agent does not exist, `503 Service Unavailable` if the
  hub runs without persona storage.

### PUT /api/v1/agents/{name}/persona

Save the agent's persona content. The hub **never writes through to a shared
template**: if the agent currently references a template (or nothing), the
first call creates a new persona owned by this agent (copy-on-write) and
re-points the Agent CR at it — stamping `ainsel.dev/updated-at` like any other
spec change. Subsequent calls update that owned persona and bump its version.

```json
{ "name": "code-reviewer", "description": "Reviews pull requests", "text": "# Persona\n\n…" }
```

- `text` is required; `name` is optional and defaults to `<agent display name> (own)`;
  an empty `description` clears it.
- The response is the same shape as `GET`, with `owned: true`.
- Access is gated by the agent (`read`/`write` on `agent`), so an owned persona
  needs no separate permission record.

**Response:** `200 OK`, `400` on validation failure (e.g. empty `text`), `404` if
the agent does not exist, `409` if the agent is externally managed (`managedBy`) or the
owned persona is itself externally managed, `500` on K8s failures, `503` without persona
storage.
Name collisions cannot occur here: uniqueness is enforced among templates only,
and an owned persona may share a name with the template it was forked from.

---

## LLM

### POST /api/v1/llm/check

Ask the hub whether a `(provider, model)` pair can actually serve a request —
the question behind the GitHub plugin's "Check now" button
(`ainsel-plugin-github`). Only the hub can answer it: the provider→base-URL
mapping and the stored API keys are hub-side; plugins hold only the two
strings. Credentials never leave the hub.

```json
{ "provider": "opencode", "model": "glm-5.1" }
```

Both fields are required. `provider` must be one of `ollama-cloud`,
`opencode`, `alibaba-cloud`, `openai`, `anthropic`, `google`; `custom` is
rejected with `400` — its URL exists only on a specific agent's spec, so a
bare pair cannot resolve it.

**How the hub answers.** It picks a *representative agent*: one visible to the
caller (plugin callers: their effective groups plus public agents; admin
sessions: all), preferring agents whose `(provider, model)` matches exactly
over provider-only matches, both in name order. Candidates without a usable
stored key are skipped — the representative is the first matching agent that
has one, so a `404` genuinely means no visible agent can probe the pair. The
probe target comes from the `shared/api/llmprovider` registry and that agent's
spec: for `ollama-cloud`, `opencode` and `alibaba-cloud` it is the provider
block's `baseUrl` override when set, else the built-in URL the agent also runs
on; for `openai`, `anthropic` and `google` it is the provider's
OpenAI-compatible endpoint (`https://api.openai.com/v1`,
`https://api.anthropic.com/v1`,
`https://generativelanguage.googleapis.com/v1beta/openai`), since the agent
itself uses the native API. An agent whose `openAI`, `anthropic` or `google`
block sets its own `baseUrl` (a gateway or proxy) is not used for the check:
the vendor endpoint would answer for a different service, and the key never
travels to an endpoint the admin did not configure. The key is read through
the agent's `apiKeySecretRef`. OpenAI probes cap the reply with
`max_completion_tokens` (its reasoning models reject `max_tokens`). It then sends the cheapest possible completion
(`POST {baseUrl}/chat/completions` with a one-token cap — `max_tokens: 1`, or `max_completion_tokens: 1` for OpenAI) with an 8 s cap; any 2xx
from the provider is `ok`.

| Status | Meaning |
|---|---|
| `200` | `{"ok":true}` — the provider resolved and the pair served. |
| `400` | Malformed body, missing field, unknown provider, or `custom`. |
| `404` | No visible agent uses this provider, or none has a usable stored key — there is nothing to probe with. On a fresh install (no agents yet) this is the expected honest answer, not a bug. |
| `405` | Non-`POST`. |
| `502` | The probe failed: upstream rejected the key, refused the connection, returned an error status, or did not answer within 8 s. The body's `error` carries a sanitized sentence (cause class only, capped at 300 chars — never the key, never an upstream response body; base URLs may appear). |
| `500` | Hub-internal failure (store errors). |

The hub **never echoes upstream statuses**: an upstream `401`/`403` (bad or
revoked key) is reported as `502`, never passed through — the plugin maps
`502` to "unreachable" but would read a passed-through `401`/`403` as "the hub
cannot be asked", hiding a real failure. The plugin-side mapping is
`2xx → ok`, `502/503/504 → unreachable` (carrying the sentence), anything
else → `unknown`.

**Access.** Plugin credentials need the `llm:check` permission (route
`/api/v1/llm`, write side — a check spends the provider's stored key and
quota). Non-plugin (session/user-token) callers must be admins; there is no
resource-scoped authz object for "llm".

**Semantics note.** The answer means "this pair can serve with the
representative agent's stored key", not "with every agent's key": two agents
on the same provider with different keys could disagree. The exact-pair
preference keeps the answer faithful to what the caller just reconciled.

---

## Agent Images

`AgentImage` resources catalog container images and the tools they advertise. The hub also runs a sync Job that boots the image with `agent --list-tools` to discover its current tool set.

Each `AgentImage` may define environment variables (`env`) to inject into every agent pod that uses the image. Env vars have an optional `secret` flag:

- When `secret` is `true`, the API **never** returns the value — it is always returned as `""` in GET/list responses to prevent leaking sensitive data.
- On update, sending `value: ""` for a secret env var means "keep the existing value": the stored value is preserved and the entry stays secret, whether or not the request repeats `secret: true` (the GET view never returns secret values, so this is the only lossless round-trip). To replace a secret, send a non-empty value; omitting `secret` keeps the flag currently stored for that name, so a rotated secret stays secret. To declassify one, send a non-empty value with an explicit `secret: false`; to remove one, drop the entry from the list. Sidecar `env` follows the same rules.

### GET /api/v1/agent-images

List all `AgentImage` resources, sorted by name. Supports `page`/`pageSize`.

**Response:** `200 OK`
```json
{
  "items": [
    {
      "id": "img-7a2c1f",
      "displayName": "Claude Coder",
      "description": "...",
      "imageURL": "registry.example.com/ainsel/claude-coder:1.2.3",
      "tools": [
        {"name": "read", "kind": "file", "description": "...", "examples": [{"title": "...", "snippet": "..."}]}
      ],
      "status": {"phase": "Ready", "lastSync": "2026-05-20T10:00:00Z", "syncError": "", "orphanTools": []}
    }
  ],
  "total": 1, "page": 1, "pageSize": 50, "totalPages": 1
}
```

### POST /api/v1/agent-images

Create an `AgentImage`. `displayName` and `imageURL` are required. The new image starts in phase `Pending`; tools are populated after the first successful sync.
Plugin-authenticated callers may additionally send `"managedBy": "plugin-<their id>"` to record themselves as the author; see [Managed resources](#managed-resources-managedby).

**Request body:**
```json
{"displayName": "Claude Coder", "description": "...", "imageURL": "registry.example.com/ainsel/claude-coder:1.2.3"}
```

**Response:** `201 Created` with the created image, `400` if required fields are missing, `500` on K8s failures.

### GET /api/v1/agent-images/{name}

Fetch one `AgentImage` by name.

**Response:** `200 OK` or `404 Not Found`.

### PUT /api/v1/agent-images/{name}

Update an `AgentImage`. All body fields are optional. Setting `tools` to a non-nil array replaces the tool list; an empty array clears it. Tool entries carry no `enabled` flag: the image's list is a catalog, not a grant — the grant is `Agent.spec.enabledTools`.

For secret env vars — top-level and sidecar alike — sending `value: ""` preserves the existing stored value and keeps the `secret` flag, regardless of the flag submitted with the entry. Send a non-empty `value` to replace the secret; an omitted `secret` keeps the stored flag, and only an explicit `secret: false` declassifies it. Drop the entry to remove it.

If any tool is removed and an existing Agent has it in `enabledTools`, the request fails with `409 Conflict` and the response body lists the affected agents and the removed tools. The request also fails with `409 Conflict` if the image is externally managed (`managedBy`). `managedBy` itself is never changed by this endpoint.

**Response:** `200 OK`, `400`, `404`, `409` (tool removal in use, or externally managed), or `500`.

### DELETE /api/v1/agent-images/{name}

Delete an `AgentImage`. Returns `409 Conflict` (with `affectedAgents`) if any Agent still references it via `imageRef.name`, or if the image is externally managed (`managedBy`).

**Response:** `204 No Content`, `404 Not Found`, `409 Conflict`, or `500`.

### POST /api/v1/agent-images/{name}/refresh-mcp

Re-discover the image's MCP tools: the hub queries each MCP server listed on the image
(`spec.mcpServers`), lists its tools, and merges them into `spec.tools` — a tool that is
still present keeps what the image already stored for it, a newly discovered one is added
with `isNew: true`, and tools the server no longer offers are removed. The image's tool
list is a catalog: it grants nothing and carries no enable/disable state (the grant is
`Agent.spec.enabledTools`). Fails with `400`
if the image declares no MCP servers, and with `409 Conflict` if the image is externally
managed (`managedBy`) — refreshing rewrites `spec.tools`.

**Response:** `200 OK` with `{"image": …, "warnings": […]}` (per-server errors are
reported as warnings), `400`, `404`, `409`, or `500`.

Each server is queried with the credential its registry row names: when
`tokenFromEnv` is set, the hub sends the value the image holds under that name as
`Authorization: Bearer …` — the same credential the operator injects into the agent
pod. A server that requires a token would otherwise answer `401` and contribute no
tools, which reads as "this server offers nothing" rather than "we were not allowed
to ask". Servers naming no env var are queried anonymously, and so are rows whose
name the image does not carry under its `env`. A plugin-seeded row (e.g.
`plugin-forgejo`) keeps answering anonymously: its `tokenFromEnv` names a
platform-owned variable such as `HUB_INTERNAL_VALIDATE_SECRET`, which the operator
injects into the agent pod rather than into the image's `env` — the console cannot
author such an image, because an image MCP server naming a platform-owned variable
is skipped with a `Degraded` condition (see the skills-MCP note below).

---

## Connectors

A connector is a `WebhookConnector` CR declaring a webhook source (see
[writing-a-connector.md](writing-a-connector.md) for the full lifecycle). The
hub generates its **id** (`c-…`), which is also the CR name and the value that
routes events (`Event.connector`, trigger `connectorRef`); the `name` in
requests and responses is a display-only label.

### GET /api/v1/connectors

List all connectors, sorted by ID. Supports `page`/`pageSize`.

**Response:** `200 OK`
```json
{
  "items": [
    {
      "id": "c-1a2b3c",
      "name": "connector-forgejo-ainsel",
      "signatureHeader": "X-Forgejo-Signature",
      "webhookEndpoint": "https://ainsel.example.com/webhooks/c-1a2b3c",
      "disabled": false,
      "status": {"ready": true}
    }
  ],
  "total": 1, "page": 1, "pageSize": 50, "totalPages": 1
}
```

### POST /api/v1/connectors

Create a connector.
Plugin-authenticated callers may additionally send `"managedBy": "plugin-<their id>"` to record themselves as the author; see [Managed resources](#managed-resources-managedby).

**Request body:**
```json
{
  "name": "connector-sentry",
  "signatureHeader": "X-Sentry-Auth-Signature",
  "groupId": "my-group"
}
```

`name` (display label) is required; `signatureHeader` defaults to
`X-Hub-Signature-256`; `groupId` is required when access control is enabled.

The hub generates an HMAC webhook secret, stores it in a Kubernetes Secret,
and returns it **once** in this response as `webhookSecretValue` — put it into
the source's webhook signing config now. The gateway operator then rolls out
the per-connector receiver Deployment, Service and ingress path.

**Response:** `201 Created`
```json
{
  "id": "c-1a2b3c",
  "name": "connector-sentry",
  "signatureHeader": "X-Sentry-Auth-Signature",
  "webhookEndpoint": "https://ainsel.example.com/webhooks/c-1a2b3c",
  "webhookSecretValue": "<hex secret, shown once>",
  "disabled": false
}
```
`400` on validation errors, `500` on K8s failures.

### GET /api/v1/connectors/{id}

Fetch one connector. The path parameter is the connector's **id** (`c-…`, the
CR name) — not the display name. The response carries `groupId` when the
connector belongs to an authz group (recorded at create time) — the route key
for `GET /api/v1/groups/{id}`; omitted when the connector has no group.

**Response:** `200 OK` or `404 Not Found`.

### PUT /api/v1/connectors/{id}

Update a connector. Body fields are optional; only present fields are
applied: `name` (new display label) and `disabled` (the enable/disable
switch). Fails with `409 Conflict` if the connector is externally managed
(`managedBy`).

**Response:** `200 OK`, `400`, `404`, `409` (externally managed), or `500`.

### POST /api/v1/connectors/{id}/rotate-secret

Rotate the connector's webhook HMAC secret. The new secret is returned once
as `webhookSecretValue`; update the source's signing config afterwards.
Fails with `409 Conflict` if the connector is externally managed (`managedBy`) and the caller is not the plugin it names.

**Response:** `200 OK` with the connector (including `webhookSecretValue`),
`404 Not Found`, `409` (externally managed), or `500`.

### DELETE /api/v1/connectors/{id}

Delete a connector. The associated webhook secret is deleted as well. Fails
with `409 Conflict` if the connector is externally managed (`managedBy`).

**Response:** `204 No Content`, `404 Not Found`, or `409` (externally managed).

---

## Plugins

A plugin is a `Plugin` CR declaring third-party code the platform routes to:
an HTTP workload already deployed in the hub's namespace, reachable through a
Kubernetes Service and pinned to an exact image digest. The event-gateway
operator fetches the manifest the plugin serves at `/ainsel-plugin.json`,
validates it, and records the result in the Plugin's status (see
[`crd-reference.md`](crd-reference.md)); the hub API below is the admin
surface for registering and governing plugins.

Reads are open to any authenticated caller: admins get the full record, and
non-admins see only plugins that are **enabled and Ready**, in a reduced
public shape (`id`, `displayName`, `version`, `manifest` — no permission or
group data). Every write is **admin-only** and each successful write inserts
an audit row (`plugin_installed`, `plugin_uninstalled`, `plugin_enabled`,
`plugin_disabled`, `plugin_permissions_approved`,
`plugin_group_access_changed`).

The plugin `id` must match `^[a-z][a-z0-9-]{0,29}[a-z0-9]$` — 2–31 characters,
not ending in `-` (it becomes a URL segment, a tool-name prefix and the Plugin
object's name, and a Kubernetes name may not end in `-`), `serviceName` must be
a DNS-1123 label (`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`, max 63 characters — the
operator interpolates it into an in-cluster URL), and `imageDigest` must match
`^sha256:[a-f0-9]{64}$` — a mutable tag would let a compromised registry push
new code silently.

### GET /api/v1/plugins

List plugins, sorted by id. Supports `page`/`pageSize`.

**Response (admin):** `200 OK`
```json
{
  "items": [
    {
      "id": "mem0",
      "displayName": "Mem0",
      "version": "1.2.3",
      "serviceName": "mem0-svc",
      "servicePort": 8081,
      "imageRepository": "ghcr.io/acme/mem0-plugin",
      "imageDigest": "sha256:…",
      "disabled": false,
      "ready": false,
      "reason": "PermissionsPending",
      "message": "Declared permissions awaiting approval: agents:read",
      "declaredPermissions": ["agents:read"],
      "groupAccess": ["platform"],
      "signature": {
        "verified": true,
        "signer": "key:abc123",
        "checkedAt": "2026-10-22T10:00:00Z",
        "message": ""
      },
      "verifiedEndpoints": ["10.0.0.1:8080", "10.0.0.2:8080"],
      "manifest": {"id": "mem0", "pluginApi": "1.0", "version": "1.2.3"}
    }
  ],
  "total": 1, "page": 1, "pageSize": 50, "totalPages": 1
}
```

Non-admin callers receive the same envelope with only enabled + Ready
plugins, each as `{"id", "displayName", "version", "manifest"}`.
`ready`/`reason`/`message` mirror the status `Ready` condition; a plugin the
reconciler has not processed yet reports `ready: false` with an empty reason.
Admin responses additionally include `signature` (with fields `verified`, `signer`,
`checkedAt`, `message`) and `verifiedEndpoints` (a list of endpoints running the
verified image digest).

### POST /api/v1/plugins

Register a plugin whose workload is already deployed. The CR is created with
**no approved permissions** — approvals are a separate admin action against
the set the manifest turns out to declare.

**Request body:**
```json
{
  "id": "mem0",
  "displayName": "Mem0",
  "serviceName": "mem0-svc",
  "servicePort": 8081,
  "imageRepository": "ghcr.io/acme/mem0-plugin",
  "imageDigest": "sha256:0123…"
}
```

`id`, `serviceName`, `servicePort` (1–65535), `imageRepository` and
`imageDigest` are required, and each is validated against the rules above —
an `id` or `serviceName` that fails its pattern is a `400`, never a write the
API server or the operator would later reject.

**Response:** `201 Created` with the plugin record. `400` on validation
errors, `409` if the id is already taken.

### GET /api/v1/plugins/{id}

Fetch one plugin. Admins get the full record; non-admin callers get the
public shape and only when the plugin is enabled and Ready — otherwise
`404`, indistinguishable from "does not exist".

**Response:** `200 OK` or `404 Not Found`.

### DELETE /api/v1/plugins/{id}
Unregister a plugin (deletes the CR; the plugin's own workload is not
touched).

**Response:** `204 No Content` or `404 Not Found`.

### POST /api/v1/plugins/{id}/enable · POST /api/v1/plugins/{id}/disable

Toggle `spec.disabled`. A disabled plugin is not routed to, the reconciler
stops fetching its manifest (`reason: Disabled`), and it disappears from
non-admin listings.

**Response:** `200 OK` with the plugin record, or `404 Not Found`.

### POST /api/v1/plugins/{id}/approve-permissions

Grant the plugin its declared permissions. The request must name **exactly**
the set in `status.declaredPermissions` (order and duplicates are ignored);
this guards against approving from a stale console view.

**Request body:**
```json
{"permissions": ["agents:read", "personas:write"]}
```

**Response:** `200 OK` with the plugin record when the sets match (the set is
copied to `spec.approvedPermissions`); `409 Conflict` otherwise, with the
current declared set named in the error body; `404 Not Found`.

### PUT /api/v1/plugins/{id}/group-access

Set which groups' background identity the plugin may act for.

**Request body:**
```json
{"groups": ["platform"]}
```

**Response:** `200 OK` with the plugin record, `400` if any group id does not
exist (spec unchanged), or `404 Not Found`.

### /api/v1/plugins/{id}/ui/{path} · /api/v1/plugins/{id}/api/{path} · /api/v1/plugins/{id}/mcp

Reverse proxy to an enabled, Ready plugin, forwarded only to one of its
`status.verifiedEndpoints`.

| Route | Auth | Methods | Upstream path |
|---|---|---|---|
| `ui/{path}` | none | GET, HEAD (else `405`) | directory of `ui.entry` + `/{path}` |
| `api/{path}` | required | any | `api.basePath` + `/{path}` |
| `mcp[/{path}]` | required | any | `mcp.path` [+ `/{path}`] |

The query string is passed through. Paths may only contain `A-Z a-z 0-9 . _ ~
- /`; `%`, `\`, `.`/`..` segments and `//` answer `400 invalid plugin path`.

Removed from the request: `Authorization`, `Cookie`, `Proxy-Authorization`,
`Forwarded`, `X-Forwarded-*`, `X-Real-Ip`, and every `X-Ainsel-*` header the
client sent. Added: `X-Ainsel-Plugin-Id`, `X-Ainsel-Forwarded-Prefix`
(`/api/v1/plugins/{id}/{surface}`), and on `api`/`mcp` with a logged-in user
`X-Ainsel-Credential` (an `ainselp_` user credential for calling back into the
hub) and `X-Ainsel-Context` (base64url JSON, same shape as
`GET /api/v1/plugin-context`, with the plugin's approved permissions). Responses
lose `Set-Cookie` and get `X-Content-Type-Options: nosniff`; they stream.

**Errors:** `404 plugin not found` (missing, disabled, not Ready, or the surface
is not in the manifest), `503 plugin has no verified endpoints`,
`503 plugin credentials are not configured`, `502 plugin unreachable`.

### GET /api/internal/plugin-tools

The operator tool list, for AInsel's MCP server (`services/mcp`) to aggregate:
it registers each entry as `<pluginId>_<name>` (see
[`mcp.md`](mcp.md#plugin-tools)). Protected by `X-Internal-Token`, like the
other `/api/internal/*` routes. The hub is the only MCP client of a plugin, so
the aggregator never talks to one — it asks the hub what exists and hands each
call back here.

Only enabled, Ready plugins contribute, and only tools whose manifest audience
is `operator` or `both` — an `agent` tool is never listed here, for anyone. A
plugin that cannot be reached contributes nothing and never fails the response:
one broken plugin must not take the whole tool list down. Entries are sorted by
plugin id, then tool name, and `name` is the plugin's own tool name — the prefix
belongs to the caller, so the hub does not rewrite it.

**Response:** `200 OK` (`tools` is always an array, never `null`)
```json
{
  "tools": [
    {
      "pluginId": "mem0",
      "name": "search_memory",
      "description": "Search the caller's memories",
      "inputSchema": {"type": "object", "properties": {"query": {"type": "string"}}}
    }
  ]
}
```

**Errors:** `401 invalid internal token`, `405 method not allowed`, `503
internal endpoints disabled` (no `HUB_INTERNAL_VALIDATE_SECRET`).

### POST /api/v1/plugin-tools/call

Run one operator-audience tool on a plugin. The plugin's `CallToolResult` is
returned unchanged, so a tool-level error stays inside the result as `isError`
rather than becoming an HTTP status.

**Auth:** a logged-in user. The route is deliberately absent from the
plugin-credential route table, so an `ainselp_` caller cannot call tools back
into the hub. The hub mints that user's plugin credential for the call, so the
tool acts as the caller, and attaches it with `X-Ainsel-Context` describing
the caller (same shape the proxy stamps) — a plugin that identifies its caller
from that header sees the user, including the admin flag.

**Request body:**
```json
{"pluginId": "mem0", "tool": "search_memory", "arguments": {"query": "…"}}
```

`pluginId` and `tool` are required; the body is capped at 1 MiB.

**Example:** an admin calls the `mem0` plugin's `search_memory` tool.

```bash
curl -X POST https://ainsel.example.com/api/v1/plugin-tools/call \
  -H "Authorization: Bearer $AINSEL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"pluginId": "mem0", "tool": "search_memory", "arguments": {"query": "deploy notes"}}'
```

The plugin receives the MCP `tools/call` with `X-Ainsel-Credential: ainselp_…`
and an `X-Ainsel-Context` header that decodes (base64url, no padding) to:

```json
{
  "pluginId": "mem0",
  "kind": "user",
  "sub": "3f1c9a2e-…",
  "username": "alice",
  "isAdmin": true,
  "permissions": ["agents:read"],
  "groups": [
    {"id": "g1", "name": "Team A", "role": "writer"}
  ],
  "invocationId": ""
}
```

`permissions` are the plugin's approved permissions (`[]` when none are
approved), and `invocationId` is empty because no agent invocation is involved.
A plugin's admin gate reads `kind` and `isAdmin` from this header, so the call
above passes it.

**Response:** `200 OK` with the plugin's `CallToolResult`. `400` on an
unparseable body or a missing `pluginId`/`tool`, `404 plugin not found` (plugin
missing, disabled or not Ready), `404 tool not found` (the plugin does not serve
that tool, or serves it to agents only — the same answer either way, so the
endpoint never discloses which tools a plugin keeps private), `502 plugin
unreachable`, `503 plugin credentials are not configured`, `405` on any method
but POST.

### POST /api/internal/plugins/<id>/agent-mcp

One plugin's tools, served as a stateless MCP streamable-HTTP endpoint for agent
runtimes. This is where the `plugin-<id>` row of the MCP registry points (see
[`administrator-guide.md`](administrator-guide.md#plugins)): the agent connects
to the hub and the hub is the MCP client of the plugin, so no plugin address,
credential or secret ever lands in an agent pod.

**Auth:** `Authorization: Bearer <HUB_INTERNAL_VALIDATE_SECRET>`, plus
`X-Ainsel-Agent: <agent name>` — required, DNS-label shaped, and validated
rather than trusted, because the name becomes the subject of the credential the
plugin sees (`kind: agent`, subject `agent:<name>`). `X-Ainsel-Invocation-Id` is
optional and must match `^[A-Za-z0-9._:-]{1,128}$`. The pi runtime sends both
headers only to URLs whose path starts with `/api/internal/plugins/`.

**Response:** the MCP session of that plugin's `agent`- and `both`-audience
tools; an operator tool is neither listed nor callable here, for any agent. The
tool list is read as the plugin's own background identity, and the credential a
call carries is minted per call for the named agent, never reused. A credential
or transport failure on a call is reported as a tool result with `isError` — the
agent asked for a tool, and the failure is about that call.

**Errors:** `401 unauthorized` (missing or wrong bearer), `400 missing or
invalid X-Ainsel-Agent or X-Ainsel-Invocation-Id`, `404 plugin not found`
(missing, disabled, not Ready, or a manifest with no `mcp` surface — a disabled
plugin is indistinguishable from one never installed), `502 plugin unreachable`,
`503 internal endpoints disabled`.

### POST /api/internal/agent-mcp

The platform's own state, served as a stateless MCP streamable-HTTP endpoint for
agent runtimes. This is where the `ainsel` row of the MCP registry points: the same
shape as the plugin endpoint above, for the hub's own data instead of a plugin's.
It is off unless `HUB_AGENT_MCP_ENABLED=true` (chart: `hub.agentMCP.enabled`).

**Auth:** `Authorization: Bearer <HUB_INTERNAL_VALIDATE_SECRET>` — the same
credential as the plugin agent endpoint, because the same runtime attaches both —
plus `X-Ainsel-Agent: <agent name>` (required, DNS-label shaped) and optionally
`X-Ainsel-Invocation-Id` (`^[A-Za-z0-9._:-]{1,128}$`). The pi runtime sends both
headers to URLs whose path starts with `/api/internal/plugins/` or equals
`/api/internal/agent-mcp`, and to no other URL.

**Tools:** the read half of the console — `list_agents`, `get_agent`,
`list_invocations`, `get_invocation`, `get_agent_logs`, `get_recent_errors`,
`get_token_usage`, `get_agent_metrics`, `query_metrics`, `get_platform_health`,
`list_mcp_servers`, `list_channels`, `get_channel_events`, `search_skills`,
`get_skill`. The mounted
set is the capability allow-list: it contains no mutating tool, and a golden test
fails when one is added. An agent may read that a trigger is paused; it cannot
pause one. Writes stay on AInsel's own MCP server (`/mcp`), which an agent is not
given. `search_skills` and `get_skill` are the catalogue endpoint's own tool
bodies, so the two surfaces cannot drift; `get_agent` masks `secret: true` env
values, as the console-facing agent view does; `get_agent_metrics` reads whichever
metrics backend the console's agents panel reads, so the two cannot disagree.

What is not mounted is the operator plane's freeform `query_logs` (LogQL) and
PromQL passthroughs. The hub restricts its own raw-query endpoint to admins for a
reason stated in its own comment — a raw query reads outside the AInsel namespace
and can cost more than the caller's whole context — and an agent-facing plane has
no more right to it than a user session does. Agents get named metrics with a
bounded window instead.

A store the hub does not run answers `"the <thing> is not configured on this
hub"` rather than an empty result: "this hub has no log table" is a different fact
from "nothing failed", and an empty array would let an agent conclude the latter.

**Errors:** `503 platform agent MCP disabled` (the flag is off) or `503
internal endpoints disabled` (no internal secret configured), `401 unauthorized`,
`400 missing or invalid X-Ainsel-Agent or X-Ainsel-Invocation-Id`. A failure of
one call is a tool result with `isError`, not a transport error.

**Row ownership.** The row is `managedBy: hub`, so the console refuses to edit or
delete it and `PUT /api/v1/mcp-servers/ainsel` cannot claim it. The syncer writes
that one row and nothing else: it never prunes, and it leaves a foreign row of the
same name alone and says so in the log.

### GET /api/v1/plugin-context

Returns the authenticated caller's context: their identity, effective permissions,
and group memberships. For plugin credentials, groups and permissions are the
effective ones after intersection with the plugin's current grants.

**Response:** `200 OK`
```json
{
  "pluginId": "mem0",
  "kind": "plugin",
  "sub": "plugin:mem0",
  "username": "",
  "isAdmin": false,
  "permissions": ["agents:read"],
  "groups": [
    {"id": "g1", "name": "Team A", "role": "writer"}
  ],
  "invocationId": ""
}
```

For regular users, `kind` is `user`, `pluginId` is empty, `permissions` is null,
and `groups` contains the user's memberships. For agent and plugin kinds,
`isAdmin` is always false.

### POST /api/v1/plugin-context/visible

Checks which resources in a named set are visible to the caller. Returns them
deduplicated in the order they appeared in the input.

**Request body:**
```json
{
  "resourceType": "agent",
  "names": ["a1", "a2", "a3"]
}
```

Valid `resourceType` values: `agent`, `agent-image`, `connector`, `trigger`,
`mcp-server`, `persona`, `skill`. Each maps to a permission (e.g. `agent`
→ `agents:read`). For plugin credentials without the required permission, the
endpoint returns `403`.

`names` must contain 1–500 items; fewer or more returns `400`.

**Response:** `200 OK`
```json
{
  "visible": ["a1", "a3"]
}
```

Each name is checked against the caller's authorization (group membership,
public/private visibility). Unknown resources are not included.

### POST /api/internal/plugins/<id>/credentials

Issues a background credential token valid for 5 minutes. The request must
originate from an IP listed in the plugin's `status.verifiedEndpoints` (the IP
of a pod running the verified image digest). `X-Forwarded-For` and `X-Real-IP`
headers are ignored; only `RemoteAddr` is checked.

Allowed only when the plugin is enabled and ready (`Ready=True`).

**Request:** Empty body, POST only.

**Response:** `200 OK`
```json
{
  "token": "ainselp_...",
  "expiresAt": "2026-10-23T12:30:00Z"
}
```

On error: `403` if the request source IP is not verified, `404` if the plugin
does not exist or is not ready, `503` if the credential issuer is not
configured (no `HUB_PLUGIN_CREDENTIAL_SECRET`).

---

## Triggers

### GET /api/v1/triggers

List all triggers, sorted by id. Supports `page`/`pageSize` plus optional filters.

**Query parameters:** `agent`, `connector` (each is an exact match against the trigger's `agentRef`/`connectorRef`; unset filters match everything).

**Response:** `200 OK`
```json
{
  "items": [
    {
      "id": "t-9c1d2e",
      "name": "Review issues",
      "agentRef": "a-3f9a2b",
      "connectorRef": "c-1a2b3c",
      "filters": [{"field": "repo", "op": "eq", "value": "ainsel-project/ainsel"}],
      "status": {"agentValid": true, "connectorValid": true}
    }
  ],
  "total": 1, "page": 1, "pageSize": 50, "totalPages": 1
}
```

### POST /api/v1/triggers

Create a trigger. `agentRef` and `connectorRef` are the agent's and connector's
**ids** (`a-…` / `c-…`, their CR names) — display names are not valid refs.
References are validated at write time and reported in `status`; `groupId` is
required when access control is enabled.

**Request body:**
```json
{
  "name": "Review issues",
  "agentRef": "a-3f9a2b",
  "connectorRef": "c-1a2b3c",
  "groupId": "my-group",
  "filters": [{"field": "repo", "op": "eq", "value": "ainsel-project/ainsel"}]
}
```

**Response:** `201 Created` with the trigger, `400` on invalid JSON, `500` on storage failures.

### GET /api/v1/triggers/{id}

**Response:** `200 OK` or `404 Not Found`.

### PUT /api/v1/triggers/{id}

Update a trigger. All body fields (`name`, `agentRef`, `connectorRef`, `filters`) are optional; references are re-validated after the update.

**Response:** `200 OK`, `400`, `404`, or `500`.

### DELETE /api/v1/triggers/{id}

**Response:** `204 No Content` or `404 Not Found`.

#### Filter operators

Each filter in the `filters` array specifies a `field`, an `op`, and either a `value` (string) or `values` (string array). Filters are combined with AND logic.

| Operator | `value` / `values` | Description |
|----------|--------------------|-------------|
| `eq` | `value` | Exact string match |
| `neq` | `value` | Not equal |
| `contains` | `value` | Field contains the value as a substring |
| `not-contains` | `value` | Field does not contain the value |
| `prefix` | `value` | Field starts with the value |
| `suffix` | `value` | Field ends with the value |
| `in` | `values` | Field value is one of the entries in `values` |
| `not-in` | `values` | Field value is not in `values` |
| `regex` | `value` | Field matches the value as a regular expression |

Operators are canonicalized before matching (case-insensitive, inner spaces
collapsed): the aliases `contains not` and `not in` are accepted and treated as
`not-contains` and `not-in`. `POST`/`PUT` reject an unknown `op` and an empty
`values` list for `in`/`not-in` with `400`.

Example with `in`:

```json
{"field": "labels", "op": "in", "values": ["bug", "urgent"]}
```

---

## Cron Triggers

Manage cron triggers — scheduled prompts delivered to an agent on a cron
schedule. See the [schema reference](crd-reference.md#crontrigger) for the
schedule syntax.

### GET /api/v1/cron-triggers

List all cron triggers, sorted by id. Supports `page`/`pageSize`
plus an optional `agent` filter (exact match against `agentRef`).

**Response:** `200 OK`
```json
{
  "items": [
    {
      "id": "c-9c1d2e",
      "name": "Daily standup summary",
      "agentRef": "a-3f9a2b",
      "schedule": "0 9 * * 1-5",
      "prompt": "Summarize open PRs and stale issues.",
      "enabled": true,
      "status": {"agentValid": true, "scheduleValid": true, "nextRun": "2026-01-05T09:00:00Z"}
    }
  ],
  "total": 1, "page": 1, "pageSize": 50, "totalPages": 1
}
```

### POST /api/v1/cron-triggers

Create a cron trigger.

**Request body:**
```json
{
  "name": "Daily standup summary",
  "agentRef": "a-3f9a2b",
  "schedule": "0 9 * * 1-5",
  "prompt": "Summarize open PRs and stale issues.",
  "enabled": true
}
```

`agentRef` (the agent's **id**, `a-…`), `schedule`, and `prompt` are required;
`enabled` defaults to `true`; `groupId` is required when access control is
enabled.

**Response:** `201 Created`, `400` on invalid JSON or missing fields, `500` on storage failures.

### GET /api/v1/cron-triggers/{id}

**Response:** `200 OK` or `404 Not Found`.

### PUT /api/v1/cron-triggers/{id}

Update a cron trigger. All body fields are optional; omitted fields are unchanged.

**Response:** `200 OK`, `400`, `404`, or `500`.

### DELETE /api/v1/cron-triggers/{id}

**Response:** `204 No Content` or `404 Not Found`.

---

## Channels

A channel is a named stream events live in. Channels live in the hub's Postgres (`channel_id` on every stored event), not in CRDs: one **connector** channel per `WebhookConnector` (where its events are born), one **agent** channel per `Agent` (its inbox), plus **custom** grouping channels. Identity is the channel id, never the name — a connector and an agent can both be labelled `forgejo`.

Subscriptions are read from two registries and reported together: `trigger` edges (connector → agent inbox, still owned by the trigger registry) and `bridge` edges (channel → channel, owned by the channel graph; at least one end must be custom and the graph must stay acyclic).

### GET /api/v1/channels

List channels with their traffic counts, sorted by activity then id. Supports `page`/`pageSize`. Query parameters: `kind` (`connector`|`agent`|`custom`), `since` (RFC 3339 start of the count window, default 24h ago).

**Response:** `{ items, total, page, pageSize, totalPages, window }`, each item:

```json
{
  "id": "ch-9f3c1a02",
  "kind": "connector",
  "name": "connector-forgejo-ainsel",
  "description": "Where connector-forgejo-ainsel events arrive",
  "entityRef": "c-1a2b3c",
  "orphaned": false,
  "createdAt": "2026-07-08T09:00:00Z",
  "updatedAt": "2026-07-08T09:00:00Z",
  "counts": { "events": 12, "unmatched": 3, "failed": 1 },
  "bridges": 1,
  "subscriptions": 2
}
```

`counts.events` counts births in the window (for an inbox, everything that reached it, born there or transferred in); `unmatched` those that no subscription transferred onward; `failed` those whose run ended in failure.

### POST /api/v1/channels

Create a custom grouping channel. Body: `{ "name", "description?", "groupId?" }` — `groupId` is required when access control is enabled. Provisioned kinds are not creatable here.

**Response:** `201 Created` with the channel.

### GET /api/v1/channels/{id}

One channel plus its `incoming` / `outgoing` subscription arrays.

### PUT /api/v1/channels/{id}

Rename a custom channel or change its description. Body: `{ "name?", "description?" }`. Provisioned channels carry their entity's name.

### DELETE /api/v1/channels/{id}

Delete a custom channel.

**Response:** `204 No Content`; `409 Conflict` while any subscription is attached.

### GET /api/v1/channels/{id}/events

The channel's timeline — events born in it plus events transferred into it. Query parameters: `limit` (default 100, max 500), `offset`, `since`, `agent`, `subject`, `match` (retired alias: `status`). Same envelope as [`GET /api/v1/events`](#get-apiv1events).

### POST /api/v1/channels/{id}/bridges

Transfer the channel's events into another. Body: `{ "to", "name?" }`.

**Response:** `201 Created` with the bridge; `400` on a self-edge, when neither end is custom, on a cycle, or when joining two provisioned channels (that pairing is a trigger); `409` when the edge already exists.

### DELETE /api/v1/channels/{id}/bridges/{bridgeId}

Remove a bridge. `{id}` must be the bridge's source channel.

**Response:** `204 No Content`; `404` when the bridge is not attached to that channel.

### GET /api/v1/channel-subscriptions

Every edge in the graph in one call, both registries merged. **Response:** `{ items, total }`. An edge is reported only when the caller may see both endpoints.

**Authorization:** a connector channel is authorized as its **connector**, an agent channel as its **agent**, a custom channel as a **channel** resource — existing grants cover provisioned streams without a new permission step.

---

## Invocations

Invocations record one dispatch of an event to an agent. They are persisted in the `invocations` Postgres table (7-day retention, aligned with `task_conversations` so a transcript never outlives the invocation that leads to it) so they survive hub restarts; the endpoint returns `503 Service Unavailable` when invocation history is not configured.

### GET /api/v1/invocations

List recent invocations, newest first. Supports `page`/`pageSize`.

**Access:** scoped to the caller — results are limited to invocations whose agent the caller can read, and `agent` naming an agent the caller cannot read returns `404`, like any other resource the caller cannot read ([#390](https://github.com/ainsel-project/ainsel/issues/390)). The `event`, `trigger`, `status` and `connector` filters narrow within that scope but cannot widen it, including the queue-state enrichment that synthesizes rows from `agent_tasks`. Admins see everything.

**Query parameters:** `agent`, `status` (one of `running`, `success`, `failure`, `timeout`), `trigger`, `event`, `connector`, `since` / `until` (RFC3339 timestamp), `limit` (max `500`; larger values are clamped down).

`connector` keeps invocations produced by any of the listed connectors. Repeat the parameter (`connector=c-1&connector=c-2`) or comma-separate one (`connector=c-1,c-2`) — both spellings mean the same set, and blank entries are ignored. Omitting it (or passing only blanks) restricts nothing. A request may name at most **50 unique connectors** (counted after both spellings are merged, trimmed and deduplicated); requests naming more are rejected with `400` rather than silently truncated, so the result set is never smaller than what was asked for.

Every row on the event-scoped list (`event=`) and on the plain list carries a `task` object when an `agent_tasks` row exists for it — including rows recorded before the invocation was enqueued, which are attached from the queue by ID. The queue-state synthesis for `event=` additionally produces a row for tasks that never got an invocation record; those rows carry `status: "queued"` (or `"failure"` for a failed task) and never `"running"`.

The `task` object is the authoritative run state: `status` is the raw queue state (`pending` / `claimed` / `completed` / `failed` / `expired`) and is ambiguous in per-task Job mode, where the row stays `pending` while the pod works. `runState` is the hub-derived display state — `queued` (no worker yet), `running` (being worked on), `success`, `failure`, `timeout` — and `startedAt` is the first evidence of work (claim or first conversation row). `stuck: true` marks a task queued past the hub's start deadline (`TASK_START_TIMEOUT_SECONDS`, default 900); a task that then waits past its pickup deadline (`TASK_EXPIRY_SECONDS`, default 1 day) is reaped to `expired` and renders as `timeout` — never picked up, the sender notified like a failed task (issue #236). Clients should render `runState`, not `status`. (That `status` is the `agent_tasks` column; the activity entry's own `status` is the retired spelling of its `match` verdict — two different fields.)

A completed task can carry the provenance of the attempts before it: `lastError` is why the most recent failed attempt died — retained after a later attempt succeeds, and deliberately *not* named `error`, because on a completed task it does not mean the task failed — and `timedOut: true` says that retained error was the runner's turn timeout (`TURN_TIMEOUT_MS`), i.e. the run succeeded only after an attempt hit the ceiling. `timedOut` is a modifier on `success`, never a state of its own: it is never set on a `queued`, `running`, `failure` or `timeout` row, and views render it as a marker beside the success state (issue #392).

**Response:** `200 OK`
```json
{
  "invocations": [
    {
      "id": "inv-1a2b3c4d",
      "agentName": "a-3f9a2b",
      "agentId": "a-3f9a2b",
      "triggerName": "t-9c1d2e",
      "eventId": "evt-abc123",
      "connector": "c-1a2b3c",
      "startTime": "2026-05-20T10:00:00Z",
      "endTime": "2026-05-20T10:00:14Z",
      "durationMs": 14000,
      "status": "success",
      "task": {"status": "completed", "attempts": 1, "runState": "success", "startedAt": "2026-05-20T10:00:01Z"}
    }
  ],
  "total": 1, "capacity": 1000,
  "page": 1, "pageSize": 50, "totalPages": 1
}
```

**Status codes:** `200`, `400` (invalid `page`/`pageSize`, or more than 50 unique `connector` values), `503` (invocation store not configured).

Each record carries `agentId` — the agent's API id (its resource name), the
route key for `GET /api/v1/agents/{id}`. Same value as `agentName` for agents
managed by the hub; carried explicitly so views never have to assume it.
The API layer fills `agentId` from `agentName`, so it is present on every
record — including ones written before the field existed — and is omitted only
when `agentName` itself is empty.

### GET /api/v1/invocations/{id}

Fetch one invocation by ID.

**Access:** requires read access to the invocation's agent; `404` otherwise — a deleted agent, an agent in a foreign group and one that never existed answer alike, like every other resource route (see [Error Format](#error-format)). An invocation carrying no agent cannot be attributed to a resource and is admin-only (`403` for other callers).

**Response:** `200 OK`, `400` if the ID is missing, `404 Not Found`, or `503`.

---

## Chat Sessions

Chat sessions let operators converse with an agent directly from the hub UI — no webhook or trigger required. Sessions are stored in the hub's database (table `chat_sessions` and `chat_messages`) and are per-user.

### GET /api/v1/chat/sessions

List chat sessions for the authenticated user. Supports `?page=` and `?pageSize=` (defaults: `1` / `20`). Optional `?agent=<name>` filters by agent.

**Response:** `200 OK`
```json
{
  "items": [
    {
      "id": "sess-abc123",
      "agentName": "code-reviewer",
      "userId": "user-1",
      "createdAt": "2026-06-22T00:00:00Z",
      "updatedAt": "2026-06-22T00:05:00Z"
    }
  ],
  "total": 1,
  "page": 1,
  "pageSize": 20
}
```

### POST /api/v1/chat/sessions

Create a new chat session.

**Request body:**
```json
{ "agentName": "code-reviewer" }
```

**Response:** `201 Created` with the session object (including an empty `messages` array). `400` if `agentName` is missing. `503` if chat is not configured.

### GET /api/v1/chat/sessions/{id}

Fetch a chat session with its full message history.

**Response:** `200 OK`
```json
{
  "id": "sess-abc123",
  "agentName": "code-reviewer",
  "userId": "user-1",
  "createdAt": "2026-06-22T00:00:00Z",
  "updatedAt": "2026-06-22T00:05:00Z",
  "messages": [
    {
      "id": 1,
      "sessionId": "sess-abc123",
      "role": "user",
      "content": "Hello",
      "tokens": 5,
      "createdAt": "2026-06-22T00:00:00Z"
    },
    {
      "id": 2,
      "sessionId": "sess-abc123",
      "role": "assistant",
      "content": "Hi there!",
      "tokens": 10,
      "createdAt": "2026-06-22T00:00:01Z"
    }
  ]
}
```

`400` if the ID is missing, `404 Not Found`.

### DELETE /api/v1/chat/sessions/{id}

Delete a chat session and all its messages.

**Response:** `204 No Content`, `400` if the ID is missing, `404 Not Found`.

### POST /api/v1/chat/sessions/{id}/messages

Send a message to the agent in an existing session. The hub forwards the message to the agent runtime via the event queue and returns immediately.

**Request body:**
```json
{ "content": "Review this PR for me" }
```

**Response:** `201 Created` with the created user message. `400` if `content` is missing/empty. `404` if the session doesn't exist.

---

## MCP Servers

Internal MCP-server registry. Endpoints return `503` when the MCP service is not wired (typical for dev clusters without the registry enabled).

### GET /api/v1/mcp-servers

List all registered MCP servers.

**Response:** `200 OK` returns a JSON array (not a paginated envelope) of:
```json
[
  {
    "name": "fs",
    "displayName": "Filesystem MCP",
    "description": "...",
    "image": {"repository": "ghcr.io/example/fs-mcp", "tag": "1.0.0"},
    "transport": "sse",
    "port": 8080,
    "path": "/sse",
    "env": [{"name": "FOO", "value": "bar"}],
    "envFrom": [{"secretRef": {"name": "fs-secrets"}}],
    "resources": {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"cpu": "200m", "memory": "128Mi"}},
    "managedBy": "user",
    "endpoint": "http://fs.ainsel.svc:8080/sse",
    "status": {"phase": "Ready", "message": ""},
    "createdAt": "2026-05-20T09:00:00Z",
    "updatedAt": "2026-05-20T10:00:00Z"
  }
]
```

### POST /api/v1/mcp-servers

Register a new MCP server. Console callers get a `"user"` row: a `managedBy` they send is ignored. A plugin-authenticated caller may stamp its own `"plugin-<plugin id>"` (any other value is a `400`). Externally managed entries under any other manager (e.g. seeded by Helm) cannot be created through this API.

**Request body:** same as the list item shape minus `endpoint`, `status`, `createdAt`, `updatedAt`.
Plugin-authenticated callers may additionally send `"managedBy": "plugin-<their id>"` to record themselves as the author; see [Managed resources](#managed-resources-managedby).

**Response:** `201 Created`, `400` on invalid body or bad `managedBy`, `409 Conflict` if the name exists, `500` on internal failures, or `503` if the MCP service is not configured.

### GET /api/v1/mcp-servers/{name}

**Response:** `200 OK`, `400` if the name is missing or contains a slash, `404 Not Found`, `500`, or `503`.

### PUT /api/v1/mcp-servers/{name}

Update an MCP server. `managedBy` on the stored record is preserved; the hub does not allow
promoting a user-managed entry to externally managed (or vice versa) through this endpoint.
Entries that are externally managed (`managedBy` — e.g. seeded by Helm or a GitOps
pipeline) cannot be updated from the console: `409 Conflict`.

**Response:** `200 OK`, `400`, `404`, `409` (externally managed), `500`, or `503`.

Changing `tokenFromEnv` rewrites the row only: existing `AgentImage`s and agents keep
the name they were written with (the agent CR holds a snapshot), and the tools
listing below sends a credential only when an image's reference names the row's
*current* variable.

### GET /api/v1/mcp-servers/{name}/tools

List the tools the server offers by forwarding a `tools/list` request to its `URL`.

The row names the credential (`tokenFromEnv`) but stores no value: the hub sends the
value of that variable from the first `AgentImage` (by name) that attaches the row
**and** whose own `mcpServers` reference names the row's current `tokenFromEnv`. An
image whose reference names a different (pre-edit) variable lends its value to
nothing. When no image qualifies — none attaches the row, none carries the variable,
or the names disagree — the request goes out anonymously, and a server that requires
a token answers `401`, which this endpoint reports as `502`.

**Response:** `200 OK` with a JSON array of `{"name": …, "description": …}`,
`400` if the name is missing or contains a slash, `404 Not Found`, `502` if the
server refused or was unreachable, `500`, or `503`.

### DELETE /api/v1/mcp-servers/{name}

Delete an MCP server. Returns `409 Conflict` for externally managed entries (`managedBy`)
and for rows an `AgentImage` still attaches (the 409 names the blocking images in
`affectedImages`).

One exception, added for issue #427: an **admin** caller may pass `force=true` to delete a
plugin-owned row (`managedBy` of `plugin` or `plugin-<id>`) whose plugin no longer manages
it — the case where a plugin upgrade stopped declaring its MCP rows and left the row stuck
forever. The hub enforces the admin gate server-side (every other caller keeps the plain
409, plugin credentials included), records an audit event (`mcp_server_force_deleted`,
target = the row name), and the deletion behaves like any other delete. `force` never
bypasses the AgentImage refusal, and rows under any other manager (`helm`, `hub`, …) keep
their refusal.

**Query parameters:**

| Param | Description |
|-------|-------------|
| `force` | `true` (admin-only): delete a plugin-owned row despite its `managedBy` stamp. Ignored for every other caller. |

**Response:** `204 No Content`, `404 Not Found`, `409 Conflict`, `500`, or `503`.

---

## Personas

Personas live in the hub's database (tables `personas` and `persona_versions`). Each persona has an opaque ULID identifier, a current version, and a full edit history. When a persona is created or updated, the hub renders a ConfigMap named `persona-<id>` into the hub's own namespace with a single `persona.md` data key holding the current text. The ConfigMap also carries:

- `labels.ainsel.dev/managed-by: hub`
- `labels.ainsel.dev/resource: persona`
- `annotations.ainsel.dev/persona-name: <name>`
- `annotations.ainsel.dev/persona-version: "<version-number>"`

The runtime mounts `persona.md` at `/etc/agent/persona.md` (consumer added in a follow-up project).

A persona is either a **shared template** — curated in the library and
referenced by any number of agents — or **owned by one agent** (`ownerAgent`
holds the Agent CR name). Owned personas are created by the hub when an agent's
persona is edited inline (see
[`PUT /api/v1/agents/{name}/persona`](#put-apiv1agentsnamepersona)) and are
hidden from the library, so editing an agent's persona never rewrites a
template other agents share.

Validation: `name` is non-empty and ≤ 200 chars, and unique **among templates**
(an owned persona may keep the name of the template it was forked from).
`description` ≤ 2000 chars. `text` is non-empty and ≤ 100 000 chars.

Personas also carry `managedBy` (see [Managed resources](#managed-resources-managedby)):
externally managed personas (e.g. seeded by Helm/GitOps) are read-only through this API.

### GET /api/v1/personas

List shared template personas (metadata only — no `text` body). Agent-owned
personas are excluded; read them through their agent.

Supports the standard `?page=` and `?pageSize=` query params. `page` defaults
to `1`, `pageSize` defaults to `50` and is clamped to `200`. Invalid values
respond `400`.

**Response:** `200 OK`
```json
{
  "items": [
    {
      "id": "01HX8YTNRD9Q3K5R6Z3SD9TXC7",
      "name": "code-reviewer",
      "description": "Reviews pull requests",
      "currentVersion": 3,
      "createdAt": "2026-05-20T09:00:00Z",
      "updatedAt": "2026-05-20T10:00:00Z"
    }
  ],
  "total": 1,
  "page": 1,
  "pageSize": 50,
  "totalPages": 1
}
```

### POST /api/v1/personas

Create a new persona. The hub generates the ULID and inserts the initial version (1).
Plugin-authenticated callers may additionally send `"managedBy": "plugin-<their id>"` to record themselves as the author; see [Managed resources](#managed-resources-managedby).

**Request body:**
```json
{
  "name": "code-reviewer",
  "description": "Reviews pull requests",
  "text": "You are a code reviewer..."
}
```

**Response:** `201 Created` with the full persona including `text` and `currentVersion: 1`. `400` on validation failures, `409` if the `name` is already in use, `500` on backend failures.

### GET /api/v1/personas/{id}

Fetch one persona, including the current `text`. Owned personas are reachable
by id (the agent workspace reads them through
[`GET /api/v1/agents/{name}/persona`](#get-apiv1agentsnamepersona) instead), but
they never appear in the list.

**Response:** `200 OK` (full Persona, plus `ownerAgent` when the persona is
owned by an agent) or `404 Not Found`.

### PUT /api/v1/personas/{id}

Apply a partial update. Any subset of `{name, description, text}` is accepted. If `text` differs from the current text, a new `persona_versions` row is inserted and `currentVersion` is bumped. If `text` is omitted or unchanged, only metadata is updated and `currentVersion` stays the same.

**Request body:**
```json
{"text": "You are a thorough code reviewer..."}
```

**Response:** `200 OK` with the updated persona, `400` on validation failure, `404` if missing, `409` on name collision or if the persona is externally managed (`managedBy`), `500` on backend failure.

### DELETE /api/v1/personas/{id}

Delete a persona. Cascades to its version history and removes the rendered ConfigMap.

The hub refuses the delete with `409 Conflict` if any Agent CR references the persona by ID (`spec.persona.id`). The response body lists the referrers so the caller can act on them:

```json
{
  "error": "persona in use",
  "referrers": [{"agentName": "code-reviewer-agent", "agentId": "code-reviewer-agent"}]
}
```

`agentId` is the agent's API id (its resource name) — the route key for
`GET /api/v1/agents/{id}`. Same value as `agentName` today; carried explicitly
so callers never have to assume it.

**Response:** `204 No Content`, `404 Not Found`, `409 Conflict` (with `referrers`, or because the persona is externally managed (`managedBy`)), or `500`.

### GET /api/v1/personas/{id}/versions

List every stored version, newest first. Metadata only — no `text`.

Supports the standard `?page=` / `?pageSize=` query params, same defaults and
bounds as `GET /api/v1/personas`.

Requires read access to the persona, same as `GET /api/v1/personas/{id}`: `401`
when the caller has no identity, `404` when the persona is neither public nor
readable by one of the caller's groups — a deleted persona, a foreign-group one
and one that never existed are indistinguishable to the caller.

**Response:** `200 OK`
```json
{
  "items": [
    {"personaId": "01HX...", "versionNumber": 3, "createdAt": "..."},
    {"personaId": "01HX...", "versionNumber": 2, "createdAt": "..."},
    {"personaId": "01HX...", "versionNumber": 1, "createdAt": "..."}
  ],
  "total": 3,
  "page": 1,
  "pageSize": 50,
  "totalPages": 1
}
```

### GET /api/v1/personas/{id}/versions/{n}

Fetch one specific historical version with its `text`.

Requires read access to the persona (`401` / `404` as above) — a version body is
persona content and is not exposed to callers who cannot read the persona.

**Response:** `200 OK` (full Version) or `404 Not Found`.

### POST /api/v1/personas/{id}/rollback

Copy the text of an older version into a new current version (incrementing `currentVersion`). The historical row is left untouched; rollback creates a new row pointing at the old text.

**Request body:**
```json
{"toVersion": 2}
```

**Response:** `200 OK` with the updated persona, `400` if `toVersion` is missing / non-positive, `404` if the persona or target version doesn't exist, `409` if the persona is externally managed (`managedBy`), `500` on backend failure.

Requires write access to the persona, same as `PUT /api/v1/personas/{id}`: `401`
when the caller has no identity, `404` when the caller is not a writer or owner
of the persona's group (and not an admin). A public persona is readable by
everyone but still only rollback-able by its writers — a denied write answers
the same opaque `404`.

---

## Skills

Skills are reusable prompt fragments stored in the hub's database (table `skills`). A skill has a name, a description, and a body (free-form text, typically markdown instructions). Personas reference skills by name; the runtime injects the body at invocation time.

**Delivery.** The database is the registry; a skill reaches an agent by being mounted into its pod from the shared `skills` ConfigMap, which the hub keeps sized to the skills that at least one `Agent` (`spec.skills`) selects. Selection is per agent — the image carries none, so two agents on the same runtime can run different skill sets. Creating a skill therefore registers it without mounting it anywhere — it is delivered when an agent enables it (via the assignment endpoints or by editing the CR), or on the hub's next delivery pass (≤10 minutes) for an enable made by editing a CR directly. Because that ConfigMap is a single Kubernetes object, it carries the apiserver's 1 MiB ceiling: a large enable can be accepted and reported but not yet mounted, and the hub retries — every 30 s while anything is undelivered, every 10 minutes once everything has landed. Catalogue size is bounded by the database, not by that ceiling.

Validation: `name` is non-empty, unique, and ≤ 200 chars. `description` ≤ 2000 chars. `body` ≤ 100 000 chars.

### GET /api/v1/skills

List all skills (metadata only — no `body`). Supports `?page=` and `?pageSize=` (defaults: `1` / `50`, max `200`).

**Response:** `200 OK`
```json
{
  "items": [
    {
      "id": "01HX8YTNRD9Q3K5R6Z3SD9TXC7",
      "name": "pr-review",
      "description": "Reviews pull requests",
      "createdAt": "2026-06-01T00:00:00Z",
      "updatedAt": "2026-06-15T00:00:00Z"
    }
  ],
  "total": 1,
  "page": 1,
  "pageSize": 50
}
```

### POST /api/v1/skills

Create a new skill.

**Request body:**
```json
{
  "name": "pr-review",
  "description": "Reviews pull requests",
  "body": "## Instructions\n\nFocus on..."
}
```

**Response:** `201 Created` with the full skill (including `body`). `400` on validation failure. `409` if a skill with that name already exists.

### GET /api/v1/skills/{id}

Fetch one skill by ID, including the full `body`.

**Response:** `200 OK`, `400` if the ID is missing, `404 Not Found`.

### PUT /api/v1/skills/{id}

Update a skill. All fields are optional; only provided fields are updated.

**Request body:**
```json
{ "description": "Updated description", "body": "## Updated..." }
```

**Response:** `200 OK` with the updated skill, `400` on validation failure, `404 Not Found`, `409 Conflict` if the skill is externally managed (`managedBy` — e.g. owned by a plugin or a GitOps pipeline).

### DELETE /api/v1/skills/{id}

Delete a skill.

The hub refuses the delete with `409 Conflict` if any `Agent` still lists
the skill in `spec.skills`. The response body lists the referrers so the
caller can act on them:

```json
{
  "error": "skill in use",
  "referrers": [{"agentName": "code-reviewer", "agentId": "code-reviewer"}]
}
```

`agentId` is the agent's API id (its resource name) — the route key for
`GET /api/v1/agents/{name}`.

A skill that is externally managed (`managedBy` — e.g. owned by a plugin or a GitOps
pipeline) cannot be deleted from the console either: `409 Conflict`.

**Response:** `204 No Content`, `400` if the ID is missing, `404 Not Found`, `409 Conflict` (with `referrers`, or because the skill is externally managed).

### Skill assignments

Assignments are the console's way of editing an agent's `spec.skills` one skill at a
time, without sending the whole list. They write the **agent** CR — never the image —
so assigning a skill affects that agent alone. A plugin credential is asked for the
same permission the check targets: `agents:write`, not `skills:write`.

#### GET /api/v1/skills/{id}/assignments

List the agents that select this skill.

**Response:** `200 OK`
```json
{"items": [{"agentName": "code-reviewer", "agentId": "code-reviewer"}]}
```

`404` if the skill does not exist. Requires read access to the skill.

#### PUT /api/v1/skills/{id}/assignments/{agentName}

Add the skill to that agent's selection. Idempotent — assigning a skill the agent
already has succeeds without touching the CR. The skill is rendered into the shared
ConfigMap immediately, so the agent has it on its next pod start rather than at the
next convergence tick.

**Response:** `204 No Content`, `404` if the skill or the agent does not exist —
or if the caller cannot write the **agent** (an assignment is a write to the
agent, so that is the resource the authorisation check targets, and a denied
caller addresses it as not found). `401` without an identity.

#### DELETE /api/v1/skills/{id}/assignments/{agentName}

Remove the skill from that agent's selection. Idempotent.

**Response:** `204 No Content`, `404` if the skill or the agent does not exist or the caller cannot write it, `401` without an identity.

### Skill catalogue MCP (internal)

`POST /api/internal/skills/mcp` — a read-only MCP server over the whole skill catalogue, for agents that need a skill they were not given.

Tier 1 delivers enabled skills as files (`/var/agent-skills`, from the shared ConfigMap) and they appear in the agent's skill list. Tier 2 is this endpoint: the catalogue stays in Postgres, and a skill costs context only when an agent actually asks for it.

| Tool | Returns |
|---|---|
| `search_skills` (`query`, `tags`, `limit`) | `id`, `name`, `description`, `tags` for up to 50 hits — **never bodies** — plus `matched` and `truncated`, so a partial page is not misread as the whole answer |
| `get_skill` (`id`) | the complete `SKILL.md`, rendered by the same function that writes the mounted file, so a fetched skill is byte-identical to an enabled one |

No write tools. `create_skill` / `update_skill` / `delete_skill` stay on the admin gateway, and the interface this endpoint is built against exposes no methods for them.

**Search.** Substring matching, case-insensitive, over `id`, `name` and `description`. There is no ranking and no semantic match, so a query phrased in words the catalogue does not use finds nothing; tags are the reliable filter. A call with no query and no tags is ordered over the whole catalogue, newest first, but still returns only `limit` of it — a bare browse shows the 20 newest, with `matched` reporting the true total and `truncated` set.

**Limits.** `limit` defaults to 20 and is clamped to 50. `matched` counts the whole result set before the clamp, so it stays a true statement about how many skills match even when the page is smaller. The endpoint is behind the hub's global per-IP limiter (default 30 rps, burst 60; `HUB_RATE_LIMIT_RPS` / `HUB_RATE_LIMIT_BURST`); there is no per-token or per-tool limit.

**Auth.** A dedicated bearer token, `HUB_SKILLS_MCP_TOKEN` — deliberately not `HUB_INTERNAL_VALIDATE_SECRET`. Unset leaves the endpoint answering `503`: configured-off, never open. The token is checked in the handler, because `/api/internal/*` bypasses the user-session middleware by design, so the handler is the only gate.

**Reachability.** In-cluster only. The hub's ingress publishes `/api/v1/*` and nothing else — which is why this sits under `/api/internal/` rather than beside the admin MCP.

**Enabling it for an agent** is configuration, not a code change: an `AgentImage` entry plus a secret env var holding the same token.

```yaml
spec:
  env:
    - name: SKILLS_MCP_TOKEN
      value: <HUB_SKILLS_MCP_TOKEN>
      secret: true
  mcpServers:
    - name: ainsel-skills
      url: http://hub.<namespace>.svc.cluster.local:8080/api/internal/skills/mcp
      tokenFromEnv: SKILLS_MCP_TOKEN
```

The env entry has to be declared on the image. The operator treats a short list of names as platform-owned and injects its own copies — `HUB_INTERNAL_VALIDATE_SECRET` among them — and an MCP server referencing one of those names is skipped with a `Degraded` condition, so `tokenFromEnv` cannot point at the internal secret. Any other name works.

---

## Stats

### GET /api/v1/stats

Aggregate dashboard tile. Returns resource counts (total + healthy) for agents, connectors, and triggers, plus the last-hour error count from the hub's `task_logs` table and the lifetime token total from Prometheus.

**Response:** `200 OK`
```json
{
  "agents":     {"total": 5, "healthy": 4},
  "connectors": {"total": 2, "healthy": 2},
  "triggers":   {"total": 12, "healthy": 11},
  "errors":     {"lastHour": 3},
  "tokens":     {"inputTokens": 120000, "outputTokens": 45000, "cacheReadTokens": 1800000, "cacheWriteTokens": 60000, "totalTokens": 2025000, "costUsd": 1.87, "cacheReported": true, "costReported": true}
}
```

`costUsd` is priced consumption — pi's `usage.cost`, priced from each model's
`spec.llm.cost` block (see the administrator guide). `cacheReported` and
`costReported` are presence flags: `false` means no data in scope ever
reported that figure — for example every agent runs an unpriced model — so
the corresponding numeric is a placeholder and readers must render it as
"not reported", never as a measured `0` or `$0.00`. A reported zero keeps its
flag `true`. See [token components](#token-components).

The tile degrades rather than fails: with no Prometheus the token fields stay at zero, and with no log store the error count stays at zero. Neither makes the request fail.

---

## Activity & Errors

The activity list is served from the hub's Postgres event queue; errors come
from the hub's own `task_logs` table. Both return `503 Service Unavailable`
when their backend is not configured.

### GET /api/v1/events

List recent events (the console's Activity page), newest first.

**Access:** scoped to the caller. An event is visible when the caller can read the connector that ingested it *or* any agent it was routed to. `connector` and `agent` filters naming a resource the caller cannot read return an empty page rather than `403`, so the parameters cannot be used to probe which resources exist. Because the scope is applied in SQL, `total` counts only rows the caller may see, so pagination stays truthful. Admins see everything.

**Query parameters:** `limit` (default `100`, max `500`), `offset`, `connector`, `agent`, `match` (`matched` | `unmatched` | `error`), `runState` (`queued` | `running` | `success` | `failure` | `timeout`), `since` (RFC3339).

The two filter axes are named after the question they answer: `match` — did the
event match a subscription? — and `runState` — what state is this run in right
now? Their retired names, `status` and `outcome`, are still accepted as aliases
for one release (`status` → `match`, `outcome` → `runState`); the current name
wins when both are sent, and a retired name with an invalid value still returns
`400` rather than being ignored. They will be removed in a later release.

**Response:** `200 OK`
```json
{
  "events": [
    {
      "id": "evt_c-1a2b3c_1716198000000000000",
      "timestamp": "2026-05-20T10:00:00Z",
      "connector": "c-1a2b3c",
      "channelId": "ch-9f3c1a02",
      "match": "matched",
      "status": "matched",
      "matches": [{"trigger": "t-9c1d2e", "agent": "a-3f9a2b", "agentId": "a-3f9a2b", "invocationStatus": "success", "runStatus": "success", "runState": "success", "taskStatus": "completed", "startedAt": "2026-05-20T10:00:01Z", "durationMs": 14000}],
      "payload": {"action": "opened", "issue": {"number": 42}}
    }
  ],
  "total": 1
}
```

`match` in the response is the match result, derived from the event's tasks: no
tasks → `unmatched`, any failed task → `error`, otherwise `matched` — the
response-side name of the same axis the `match` query parameter filters on.
`status` is its retired spelling, emitted with the same value for one release and
removed together with the query aliases. `matches`
entries carry the raw invocation
status (`invocationStatus` — the `invocations.status` column, within retention; its
retired spelling `runStatus` is emitted alongside it) plus the hub-derived `runState` —
`queued`, `running`, `success`, `failure`, `timeout`, or `unknown` — computed
from the task row, the start evidence (claim or first conversation row) and the
invocation record, so every view agrees on one value; `stuck: true` marks a task
queued past the hub's start deadline; `timedOut: true` marks a success whose
earlier attempt died on the runner's turn timeout (a modifier on
`runState: "success"`, never a state of its own — see the `task` object under
[`GET /api/v1/invocations`](#get-apiv1invocations)). Each match also carries `agentId` — the
agent's API id (its resource name), the route key for
`GET /api/v1/agents/{id}` — so callers can link the match without assuming
`agent` is the id. `timeout` only occurs when no task backs
the match and the invocation record itself is terminal; rows with nothing behind
them at all are `unknown`. `runState` filters on that derived state in SQL, so
the console's State filter walks the whole history, not just the loaded page.
A task with no invocation record still matches `queued`/`running` (the task is
the evidence). An attempt the runner's turn timer killed closes its own
invocation record as `timeout` (not `failure`), so it matches `runState=timeout`;
rows nacked before that change kept `failure`, so the counts are discontinuous at
deploy time. Note that terminal filter values stay invocation-derived in SQL
while the rendered state makes the task authoritative: a retried task that
completed while an older invocation record says `failure` renders `success` yet
still matches `runState=failure`.

**Status codes:** `200`, `400` (invalid parameters), `500`, `503` (event queue not configured).

### GET /api/v1/events/{id}

One event with the same shape as a list entry.

**Access:** as [`GET /api/v1/events`](#get-apiv1events). An event the caller may not read returns `404` rather than `403`, so an event ID cannot be used to confirm that another tenant's event exists.

**Response:** `200 OK`, `404 Not Found`, or `503`.

### GET /api/v1/errors

List recent error-level agent log entries (from the hub's `task_logs` table).

**Access:** scoped to the caller, exactly like [`GET /api/v1/observability/logs`](#get-apiv1observabilitylogs) — error messages routinely quote the payload that failed. `agent` naming an agent the caller cannot read returns `404`, not `403`, so the filter cannot confirm the agent exists. Admins see everything.

**Query parameters:** `limit` (default `50`), `agent`, `since` (RFC3339, default 24h ago).

**Response:** `200 OK`
```json
{
  "errors": [
    {
      "id": "err-123",
      "timestamp": "2026-05-20T10:00:00Z",
      "severity": "error",
      "source": "agent",
      "agent": "a-3f9a2b",
      "message": "...",
      "details": {"...": "..."}
    }
  ],
  "total": 1
}
```

**Status codes:** `200`, `502` (query failed), `503` (the hub has no database to read task logs from).

### GET /api/v1/queue/info

Queue counters, straight off the event queue's own tables — the totals behind the
dashboard's queue panel.

**Access:** no per-resource scope is applied; these are counts, not rows, so no
payload is disclosed.

**Response:** `200 OK`
```json
{
  "events_total": 1284,
  "events_unrouted": 37,
  "tasks_pending": 2,
  "tasks_claimed": 1,
  "tasks_completed": 1240,
  "tasks_failed": 4,
  "tasks_expired": 1
}
```

`events_unrouted` counts events with no `routed_at`. `tasks_expired` counts tasks
that reached the terminal `expired` status — never picked up before the pickup
deadline — kept apart from `tasks_failed` because the task itself never ran.

**Status codes:** `200`, `503` (the event queue is not configured).

### GET /api/v1/queue/recent

The most recent events on the queue, newest first.

**Access:** the same scope as [`GET /api/v1/events`](#get-apiv1events) — these
events carry the raw webhook payload. A `connector` the caller cannot read returns
an empty list rather than `403`, so the parameter cannot probe which connectors
exist.

**Query parameters:** `count` (default `20`, max `100`; a non-positive or
unparsable value falls back to the default), `connector`, `filter` — a subject
pattern of the form `<connector>.<eventType>` with `*`/`>` wildcards, e.g.
`forgejo.push`, `forgejo.*`, `*.push`, `forgejo.>`.

**Response:** `200 OK` — a bare JSON array (not a paginated envelope), each element
a stored event with its raw payload:
```json
[
  {
    "id": "evt_c-1a2b3c_1716198000000000000",
    "connector": "c-1a2b3c",
    "channelId": "ch-9f3c1a02",
    "headers": {"X-GitHub-Event": ["issues"]},
    "data": {"action": "opened"},
    "raw": "{\"action\":\"opened\"}",
    "received_at": "2026-05-20T10:00:00Z"
  }
]
```

The array is never `null`; an empty result is `[]`. Note the snake_case field
names — this is the queue's own record shape, shared with the worker protocol,
not the camelCase the rest of the API uses.

**Status codes:** `200`, `503` (the event queue is not configured).

---

## Observability — Metrics

Hub event metrics and per-agent token usage. Responses are cached server-side for ~30 s, keyed by backend so a hub cannot answer from the source it no longer uses.

Two backends can answer, and every response says which one did in its `source` field:

| `source` | Reads | Endpoints | Point value |
|----------|-------|-----------|-------------|
| `postgres` | The rows the hub wrote while routing (`events`, `agent_tasks`, `task_logs`) and the conversation rows agents report (`task_conversations`) | `metrics/summary`, `metrics/timeseries`, `metrics/tokens/summary`, `metrics/tokens/timeseries` and `metrics/tokens/by-subject` | a count inside that bucket |
| `prometheus` | The hub's counters, scraped from `/metrics`, plus the agent runtime's token counters | those five when pinned or when there is no database, plus raw PromQL | a per-second rate for the rate-backed counters, otherwise the counter total |

The hub's own records answer the summary and timeseries by default, on every install, whether or not a Prometheus exists. The counters describe the same routing decisions those rows record, and the rows are the better witness: a counter restarts at zero with its pod, while `events` and `agent_tasks` retain history for the configured queue retention (30 days by default). A wider window reports only the rows still retained. Set `observability.metricsSource` (`HUB_METRICS_SOURCE`) to `prometheus` to pin the counters — for a window wider than the raw retention (7 days for `task_logs`, 30 days for the queue tables by default), they remember more than the retained rows. A pinned backend that is not configured returns `503` naming it, rather than falling back silently.

Raw PromQL (`metrics/query`) returns `503` naming Prometheus as the missing backend
on any install without one — since #411 it is the only endpoint that still requires
Prometheus. The token tiles and the tokens-by-subject table answer from the hub's
own `task_conversations` rows by default — every token component pi reports, cache
traffic included, and (since migration 0024) the subject each turn ran under, is
persisted there. `502` means the backend was reachable and the query failed.

### GET /api/v1/observability/metrics/summary

Counts for the four hub metrics: events received, trigger matches (one per agent an event matched to), events delivered to at least one agent, and errors. `routingErrors` counts error-level task logs in the window — the same entries the Errors page lists.

Pass `?range=1h|6h|24h|7d` for the counts inside that window; omit it for everything so far, which means the lifetime counter total under Prometheus and everything still retained under Postgres.

**Response:** `200 OK`
```json
{
  "eventsConsumed": 12345,
  "triggersMatched": 4567,
  "eventsRouted": 4500,
  "routingErrors": 12,
  "updatedAt": "2026-05-20T10:00:00Z",
  "source": "postgres"
}
```

### GET /api/v1/observability/metrics/timeseries

One metric across a window in `step`-wide points. The unit depends on `source`. A Prometheus point is the per-second rate of the metric's rate query (every metric currently queryable has one; one without would report its raw counter total). A Postgres point is a count inside that bucket. Both return a **dense** series — every bucket across the window, gaps zero-filled — so a chart can place points by index without inventing its own bucketing.

**Query parameters:**
- `metric` — one of `events_consumed`, `triggers_matched`, `events_routed`, `routing_errors` (default `events_consumed`).
- `range` — one of `1h`, `6h`, `24h`, `7d` (default `1h`).

**Response:** `200 OK`
```json
{
  "metric": "events_consumed",
  "range": "1h",
  "step": "30s",
  "points": [{"timestamp": "2026-05-20T09:00:00Z", "value": 0.42}],
  "source": "prometheus"
}
```

**Status codes:** `200`, `400` on an unknown metric or range — including a metric the active backend cannot answer, which is refused rather than drawn as an empty chart — `502`, `503`.

### GET /api/v1/observability/metrics/agents

Per-agent token consumption and invocation counts. Served from the hub's own
`task_conversations` and `invocations` rows by default; the agent-side counters
answer only when `observability.metricsSource` pins `prometheus` or the hub has
no database.

**Query parameters:**

| Param | Description |
|-------|-------------|
| `range` | Optional. `1h`, `6h`, `24h` or `7d`; windows the records read. Every option is inside retention (conversations, invocations and task logs are pruned after 7 days); omitted means everything still retained — retained, not lifetime. The Prometheus path reads all-time counters and ignores `range`. Invalid values return `400`. |

**Response:** `200 OK`
```json
{
  "agents": [
    {"agent": "a-3f9a2b", "agentName": "Reviewer", "inputTokens": 12000, "outputTokens": 4500, "cacheReadTokens": 180000, "cacheWriteTokens": 9000, "totalTokens": 205500, "invocations": 42, "failures": 2, "avgDurationMs": 31400, "cacheReported": true}
  ],
  "updatedAt": "2026-05-20T10:00:00Z",
  "source": "postgres"
}
```

`invocations` counts every status (including `running`) started inside the
window, matching `GET /api/v1/invocations?agent=<name>` for the same window.
`failures` counts `failure`/`timeout` statuses and `avgDurationMs` averages the
completed invocations; both are populated on the records path only and read as
zero under `source: "prometheus"`. `cacheReported` is the row's presence flag
for the cache components (see [token components](#token-components)).

### GET /api/v1/observability/metrics/tokens/summary

Token totals over the requested window with previous-period comparison (`previousTotalTokens` sums the equally-long window ending at `from`/`since`).

**Query parameters:** `range` — one of `1h`, `6h`, `24h`, `7d`, `30d`, `90d` (default `24h`), or an explicit window `from=<RFC 3339>&to=<RFC 3339>` (both required, `from` before `to`; wins over `range`). A window that reaches past the raw conversation retention (`task_conversations`, 7 days by default — see [issue #417](https://github.com/ainsel-project/ainsel/issues/417) and `HUB_TOKEN_ROLLUP_RETENTION_DAYS`) is answered from the daily `token_rollups` table for the completed days and the raw rows for the rest, so the tile still reports history the raw rows no longer hold.

**Window granularity on the records path.** Days fully before the raw retention are answered from the daily `token_rollups` table, which has whole-UTC-day grain. A `from` that falls mid-day on such a day is therefore floored to midnight: the rollup half can include hours before `from`, so a `from`/`to` window overlapping pruned territory is approximate at its start edge by up to one day. Windows entirely inside the raw retention are exact.

**Response:** `200 OK`
```json
{
  "source": "postgres",
  "inputTokens": 8400,
  "outputTokens": 3200,
  "cacheReadTokens": 142000,
  "cacheWriteTokens": 6100,
  "totalTokens": 159700,
  "costUsd": 0.42,
  "cacheReported": true,
  "costReported": true,
  "previousTotalTokens": 9100,
  "updatedAt": "2026-05-20T10:00:00Z"
}
```

#### Token components

`totalTokens` is the sum of all four components. Agents publish them as separate
`token_type` series on `agent_tokens_used_total` because the upstream provider reports
prompt-cache traffic apart from billable input: `inputTokens` **excludes**
`cacheReadTokens` and `cacheWriteTokens`. A total built from input and output alone
under-reports real consumption by the whole cached volume, which in an agent loop is
usually the large majority of the prompt.

`cacheReadTokens / (inputTokens + cacheReadTokens + cacheWriteTokens)` is the cache hit
rate. Presence is a separate fact: `cacheReported` is `true` only when the data in scope
reported a cache figure at least once — either cache column counts, since the
flag is one presence group for the read/write pair; a reported `0` is
a measured zero hit rate and keeps the flag `true`. Providers without prompt caching report nothing, so their fields
carry `cacheReported: false` and the summed zeros are placeholders: readers must render
them as "not reported", never as a measured `0%`.

`costUsd` is the priced counterpart: pi computes it per message from the model's cost
block (`spec.llm.cost`, USD per million tokens for each of the four components), the
runtime reports it on each conversation row and as `agent_cost_usd_total`, and the hub
sums whichever source answers the query. Cache traffic is priced separately from input
— at very different rates — so a cost derived from an input+output total alone would be
wrong in both directions at once. A model without a cost block reports no figure at all:
`costReported: false`, which is a different fact from a priced model whose runs happen
to cost nothing (`costReported: true`, `costUsd: 0`).

### GET /api/v1/observability/metrics/tokens/timeseries

Token-usage sparkline. Within a day the series is stepped at 30-minute
intervals; a window wider than a day (`7d`, `30d`, `90d`, or a longer
`from`/`to` window) is stepped in whole UTC days instead — one 24h bucket per
day, so a long history stays readable at a fixed point count. Points sum every
token component, cache traffic included. Presence is reported on
`tokens/summary` and the by-subject/by-event rows only: each point here is a
single summed total with no cache or cost component to qualify, so the
series carries no `cacheReported`/`costReported` flag — a bucket of
unreported-cache traffic is indistinguishable from a bucket of genuine usage
and is deliberately drawn as a real value.

**Query parameters:** `range` — one of `1h`, `6h`, `24h`, `7d`, `30d`, `90d` (default `24h`), or an explicit window `from`/`to` as on `tokens/summary`. Days past the raw conversation retention come from the `token_rollups` table; the current day always comes from the raw rows. Sub-24h stepping (the 30-minute buckets) reads raw rows only, so it is available only inside the raw retention; a sub-day step over a pruned window answers dense zeros. Day-granularity buckets also carry the start-edge day-flooring described on `tokens/summary`.

**Response:** `200 OK`
```json
{
  "source": "postgres",
  "range": "24h",
  "step": "30m0s",
  "points": [{"timestamp": "2026-05-19T10:00:00Z", "value": 510}]
}
```

### GET /api/v1/observability/metrics/tokens/by-subject

One row per `(agent, repo, eventType, model)` tuple over the requested
window, with the priced cost. The hub's conversation rows answer by default —
plus the `token_rollups` daily rows for completed days past the raw retention —
grouped by the subject columns migration 0024 added; the counters answer when
the source is pinned or the hub has no database, and the response reports which
one answered in `source`. Rows written before migration 0024 carry no subject
and group under the empty string.

**Query parameters:** `range` — one of `1h`, `6h`, `24h`, `7d`, `30d`, `90d` (default `24h`), or an explicit window `from`/`to` as on `tokens/summary`.
`match` — keep only rows whose subject (`repo`) matches a pattern. The hub treats the subject as an opaque string split on `/`: `*` matches within one segment, `**` matches any number of whole segments, so `match=acme/**` keeps everything under `acme/`.
`group` — fold the rows to one per `(agent, captured segment)`, where the pattern holds exactly one whole-segment `{}`: `group={}/**` buckets by the first segment, `group=acme/{}` by the second segment under `acme/`. Rows the pattern does not match are left out; the empty (unknown) subject captures as `""`. A grouped row carries the capture in `group`, sums tokens and cost, and leaves `repo`, `eventType` and `model` empty. Its `cacheReported`/`costReported` flags are `true` when any contributing row reported the figure, so the issue #75 "not reported" semantics survive the grouping.
A malformed `match` or `group` is `400`, and so is `groupBy`, which v0.5.0 accepted and this replaces (`group={}/**` is the old `groupBy=org`). The hub attaches no meaning to the segments; a caller that knows its domain (an owner, a project) maps the buckets back to its own names.

**Response:** `200 OK`
```json
{
  "range": "24h",
  "rows": [
    {"agent": "a-3f9a2b", "agentId": "a-3f9a2b", "repo": "ainsel-project/ainsel", "eventType": "issue.opened", "model": "gpt-4", "inputTokens": 2400, "outputTokens": 900, "cacheReadTokens": 38000, "cacheWriteTokens": 1500, "totalTokens": 42800, "costUsd": 0.31, "cacheReported": true, "costReported": true}
  ],
  "updatedAt": "2026-05-20T10:00:00Z",
  "source": "postgres"
}
```

An empty `repo` means unknown — the subject the runner did not report — and readers render it as such rather than dropping the row.

Each row carries `agentId` — the agent's API id (its resource name), the route
key for `GET /api/v1/agents/{id}`. Rows always carry `agentId` when the agent
label is known — including for agents that no longer exist — so clients should
resolve it against the agents list before linking (which is what the console
does).

### GET /api/v1/observability/metrics/query

Thin raw proxy to Prometheus for freeform PromQL, intended for MCP tools and operators. Returns the upstream JSON response unmodified.

**Query parameters:** `query` — a PromQL expression (required); `time` — optional evaluation timestamp (RFC3339 or unix).

**Access:** admin only (`403` otherwise, `401` without an identity). This is an escape hatch rather than a dashboard input — the UI reads the structured `summary`/`timeseries`/`agents`/`tokens/*` endpoints above, which build their own namespace-scoped PromQL. Leaving a raw proxy open to every authenticated user let them read series from outside the AInsel namespace and submit arbitrarily expensive expressions.

The handler also rejects a query that does not mention `namespace="<ns>"` or `namespace=~"<ns>"`. That check is a substring heuristic and not a PromQL parse: an expression such as `up{namespace="<ns>"} or up` satisfies it while still selecting unscoped series. It is a backstop against an operator typo, not an access control — the admin requirement is.

With no authorization backend configured (local development) there is no notion of admin, so the endpoint is open, matching the rest of the API in that mode.

---

## Observability — Logs

### GET /api/v1/observability/logs

Tail recent agent log lines from the hub's own `task_logs` table, populated by agents over `POST /api/internal/task-logs` — no external log backend is involved. Also accessible (with the same handler) at `GET /api/observability/logs`.

**Query parameters:**
- `app` — agent name to filter by.
- `range` — one of `1h`, `6h`, `24h` (default `1h`).
- `since` — Go duration string (e.g. `90m`); overrides `range`.
- `limit` — positive integer, default `500`, capped at `1000`.

**Access:** scoped to the caller — results are limited to agents the caller can read, so omitting `app` returns only those agents' logs rather than every agent's. `app` naming an agent the caller cannot read returns `404`, not `403`, so the filter cannot confirm the agent exists. Admins see every agent's logs.

**Response:** `200 OK`
```json
{
  "logs": [
    {"timestamp": "2026-05-20T10:00:00.123Z", "message": "...", "labels": {"app": "ainsel-agent-foo"}}
  ],
  "total": 1,
  "query": "{namespace=\"ainsel\",app=~\".+\",app!=\"ainsel-hub\"}"
}
```

**Status codes:** `200`, `400` on invalid `limit`/`range`, `502` when the task-log query fails, `503` when the hub has no database to read it from.

---

## Observability — Conversations

### GET /api/v1/observability/conversations

Return agent conversation messages captured from agent turns and stored in the `task_conversations` table. These are the messages the hub's event detail view uses to render the communication for an event/invocation (user prompt, assistant thinking/text, tool calls, and tool results).

**Access:** scoped to the caller — results are limited to agents the caller can read, and `agent` naming an agent the caller cannot read returns `404`, not `403`, so the filter cannot confirm the agent exists. `invocation` and `correlation` narrow within that scope but cannot widen it. Admins see everything.

**Query parameters:**
- `agent` — filter by agent name.
- `invocation` — filter by invocation ID.
- `correlation` — filter by correlation ID.
- `limit` — max messages, default `100`, capped at `500`.

**Response:** `200 OK`
```json
{
  "messages": [
    {
      "id": 12,
      "invocationId": "inv-1a2b3c4d",
      "correlationId": "corr-9f8e7d",
      "agentName": "a-3f9a2b",
      "role": "assistant",
      "content": "[{\"type\":\"text\",\"text\":\"Looking into this issue...\"}]",
      "model": "unsloth/gpt-oss-120b-GGUF:F16",
      "inputTokens": 2400,
      "outputTokens": 900,
      "cacheReadTokens": 38000,
      "cacheWriteTokens": 1500,
      "costUsd": 0.31,
      "stopReason": "end_turn",
      "createdAt": "2026-05-20T10:00:05Z"
    }
  ],
  "total": 1
}
```

Each message has the fields `id` (number), `invocationId`, `correlationId`, `agentName`, `role` (`user` | `assistant` | `toolResult`), `content` (a JSON **string** — see encoding note below), `model`, `inputTokens`, `outputTokens`, `cacheReadTokens`, `cacheWriteTokens`, `costUsd`, `stopReason`, and `createdAt` (RFC3339). The token and cost fields are per-message pi usage figures (see [token components](#token-components)). `cacheReadTokens`, `cacheWriteTokens` and `costUsd` are **omitted from the response** when the runtime reported no figure — a provider without prompt caching, an unpriced model, or a row (like any `user` or `toolResult` row) that carries no usage at all — which is a different fact from a reported `0`. (These fields are nullable in the store but serialized with `omitempty`, so on the wire the not-reported marker is the *absence of the key*, never a `null` value; a present key always carries a measured number.) Rows written before migration 0025 stored ambiguous zeros; the migration backfills them to NULL in the store, so pre-migration rows read as not reported too.

**`content` encoding:** `content` is always a JSON-encoded string. For `user` and `assistant` messages it decodes to an array of blocks: `{"type":"text","text"}`, `{"type":"thinking","text"}`, and `{"type":"toolCall","id","name","arguments"}`. For `toolResult` messages it decodes to a single object: `{"toolCallId","isError","content"}`.

**Status codes:** `200`, `405` (wrong method), `502` (query failure), `503` (log backend not configured).

---

## Groups

Groups are the authorization unit for every resource (see
[access control](./access-control.md)). The group CRUD and member endpoints are
under `/api/v1/groups`; the resources view is documented here.

### GET /api/v1/groups/{id}/resources

List every resource whose group mapping points at this group, across all group
resource types (`agent`, `agent-image`, `connector`, `persona`, `skill`,
`channel`, `mcp-server`, `trigger`, `cron-trigger`). Names are resolved
server-side from the owning stores, so items always carry a display name
(falling back to the identifier) rather than a bare id. Rows whose object no
longer exists are dropped.

Access control matches the per-type list endpoints: a caller sees a resource
when they can read it — member of the group, public when `?includePublic=true`
is passed, or admin. A non-member therefore sees only the public items (or
nothing). Derived channels (connector/agent channels) have no group mapping of
their own — they belong to their connector/agent and appear through those
panels, never double-counted here. Agent-owned personas are likewise omitted;
they are addressed through their owning agent. Results are capped at 200 items
per type.

**Response:** `200 OK`
```json
{
  "items": [
    {"type": "agent", "id": "review-bot", "name": "Review Bot", "public": false},
    {"type": "trigger", "id": "t-01ABC", "name": "On issues", "public": false, "agentRef": "review-bot"}
  ]
}
```

`agentRef` is populated for `trigger` and `cron-trigger` items only. If one
type's backing store fails, that type is omitted from the response rather than
failing the whole summary.

**Status codes:** `200`, `404` for an unknown group, `405` for non-GET methods.

---

## Users

The user registry backs authentication and authorization. Local users carry
the ID `local:<username>`; OIDC users are persisted under their OIDC subject.

### GET /api/v1/users

List all registry users. Any authenticated user may call this.

**Response:** `200 OK` — array of user objects:
```json
[
  {"id": "local:alice", "email": "alice@example.com", "username": "alice", "isAdmin": false, "disabled": false, "createdAt": "2026-10-01T12:00:00Z", "updatedAt": "2026-10-19T12:00:00Z"}
]
```

### POST /api/v1/users

Create a locally-managed user (admin only).

**Request:** `{"username": "alice", "password": "...", "email": "alice@example.com", "isAdmin": false}`

**Status codes:** `201`, `400` on an invalid username/password, `409` if the user already exists.

### GET /api/v1/users/{id}

Fetch one user. **Status codes:** `200`, `404`.

### PATCH /api/v1/users/{id}

Partial update (admin only). Any subset of the fields below; omitted fields are
untouched. Returns the updated user object (same shape as the list above).

| Field | Meaning |
|-------|---------|
| `isAdmin` | Grant or revoke the admin role. Demoting the last admin is rejected. |
| `password` | Admin password reset for users with local credentials. Invalidates that user's existing session JWTs (token versioning). |
| `disabled` | Disable or re-enable the account without deleting it. Group memberships and user tokens are kept; while disabled, login, session JWTs, and user tokens all fail with `401`. See [access control](./access-control.md). |

Guards when disabling: an admin cannot disable their own account, and the last
admin cannot be disabled. Disabling does not force-teardown an open
`/api/v1/ws` connection (see the caveat in
[access control](./access-control.md)).

**Status codes:** `200`, `400` on an invalid new password or malformed body, `403` for non-admin callers, `404` for an unknown user, `409` with `"cannot disable your own account"`, `"cannot disable the last admin"`, or `"cannot demote the last admin"`.

### DELETE /api/v1/users/{id}

Delete a registry user (admin only). Guards: no self-deletion; the last admin
cannot be deleted. **Status codes:** `204`, `403`, `404`, `409`.

---

## Tokens

### GET /api/v1/tokens

Per-`(agent, repository, issueNumber, model)` token consumption. The hub's own conversation rows (`task_conversations`, kept for 7 days) answer by default, on every install, whether or not a Prometheus exists; set `observability.metricsSource` to `prometheus` to pin the agent runtime's counters instead. A pinned backend that is not configured returns `503` naming it, rather than falling back silently. The response names the backend that answered in `source`.

**Query parameters:** `agent`, `repository`, `issueNumber` (exact-match filters, applied server-side on both backends), `since`, `until` (RFC 3339; bound the window on the records path — absent means everything the hub still retains; the Prometheus path reads cumulative counters and has no window).

**Response:** `200 OK`
```json
{
  "tokens": [
    {"agent": "a-3f9a2b", "repository": "ainsel-project/ainsel", "issueNumber": "42", "model": "unsloth/gpt-oss-120b-GGUF:F16", "inputTokens": 2400, "outputTokens": 900, "cacheReadTokens": 38000, "cacheWriteTokens": 1500, "totalTokens": 42800, "costUsd": 0.31, "cacheReported": true, "costReported": true}
  ],
  "total": {"inputTokens": 2400, "outputTokens": 900, "cacheReadTokens": 38000, "cacheWriteTokens": 1500, "totalTokens": 42800, "costUsd": 0.31, "cacheReported": true, "costReported": true},
  "source": "postgres"
}
```

`costUsd` is priced consumption — the conversation rows' `cost_usd` on the
records path, the `agent_cost_usd_total` counter on the Prometheus path. The
per-row `cacheReported`/`costReported` flags say whether any row in the group
ever reported that figure (see [token components](#token-components)); when
false, the summed numeric is a placeholder for "not reported" — for example an
agent whose models carry no `spec.llm.cost` block — and must not be rendered
as a measured `0` or `$0.00`. Rows written before the subject columns existed
carry an empty `issueNumber` (subject unknown); they are included, never
dropped. Component semantics are described under
[token components](#token-components).

**Status codes:** `200`, `400` on a non-integer `issueNumber` or a malformed `since`/`until`, `502` on a backend query failure, `503` when no metrics backend is configured (or when Prometheus is pinned but its URL is unset).

---

## WebSocket

### GET /api/v1/ws

Upgrade to a WebSocket. The hub pushes a stream of JSON envelopes:

```json
{"type": "stats", "data": { ... same shape as /api/v1/stats ... }}
{"type": "event", "data": { ... ActivityEntry ... }}
{"type": "error", "data": { ... ErrorEntry ... }}
```

Immediately after the upgrade the server writes one `stats` snapshot. The `event` frame carries the same `ActivityEntry` shape as `GET /api/v1/events`, so its match verdict is `match` — with the retired `status` spelling alongside it for one release. Subsequent messages are broadcast by hub-internal publishers (stats poller, event consumer, error consumer). Incoming client messages are read solely to detect disconnects; they are not interpreted.

**Status codes:** `101 Switching Protocols` on success, `400` if the upgrade handshake fails.

---

## Me

### GET /api/v1/me

Echo the authenticated user as forwarded by the ingress middleware (Authelia or equivalent). The hub reads the `Remote-User`, `Remote-Name`, `Remote-Email`, and `Remote-Groups` headers; when the user header is missing, `username` defaults to `"anonymous"`.

**Response:** `200 OK`
```json
{"username": "alice", "name": "Alice Doe", "email": "alice@example.com", "groups": "admins,operators"}
```

---

## Audit

### GET /api/v1/audit/auth-events

Admin-only list of persisted auth events, newest first
(`occurred_at DESC, id DESC`). Accepts the standard pagination parameters.

Auth events are written at the same sites as the structured `auth_event` log
lines, with the same event names: `auth_login`, `auth_login_failed`,
`auth_password_changed`, `user_created`, `user_password_reset`,
`user_deleted`. Rows contain no secrets — the write path never sees a
password or token.

**Query parameters:**

| Param | Description |
|-------|-------------|
| `user` | Matches `actorSub` **or** `target` — everything involving one user in one query. |
| `type` | Event type, exact match. Repeatable; multiple values are OR-ed. |
| `from` | RFC3339 timestamp, inclusive lower bound on `occurredAt`. |
| `to` | RFC3339 timestamp, exclusive upper bound on `occurredAt`. |
| `page` / `pageSize` | See the pagination table at the top of this document. |

**Response:** standard envelope, `items` sorted newest-first:

```json
{
  "items": [
    {
      "id": 42,
      "occurredAt": "2026-10-19T06:13:33.123Z",
      "actorSub": "local:admin",
      "eventType": "user_created",
      "target": "local:carol",
      "sourceIp": "203.0.113.7",
      "outcome": "success"
    }
  ],
  "total": 1,
  "page": 1,
  "pageSize": 50,
  "totalPages": 1
}
```

Semantics and caveats:

- `actorSub` is the acting user. On `auth_login_failed` against a
  non-existent user it is the derived local id (`local:<username>`) of the
  *attempted* username — the attempt is the signal worth recording.
- `target` equals `actorSub` for self-events (login, password change) and the
  affected user id for admin actions — except `mcp_server_force_deleted`
  (issue #427), whose target is the deleted MCP server name.
- `sourceIp` is the first `X-Forwarded-For` entry when present, else the peer
  address. XFF is spoofable if the hub is exposed directly without a trusted
  proxy; acceptable for this audit surface.
- In `oidc` mode only the three user-management event types appear: OIDC
  logins complete at the issuer and never reach the hub backend.
- Non-admins get `401` (anonymous) or `403` (authenticated non-admin, and any
  caller in `none` mode where no admin concept exists). Unparseable
  `page`/`pageSize`/`from`/`to` return `400`. A missing audit store returns
  `503`; in practice the hub refuses to start without `HUB_DB_URL`, so this
  is a defensive path rather than an operational mode.
- Retention: rows older than `HUB_AUTH_EVENT_RETENTION_DAYS` are deleted
  hourly (`0` disables age-based deletion), then the table is trimmed to
  `HUB_AUTH_EVENT_MAX_ROWS` rows (newest kept; `0` disables the cap). See
  [configuration](../services/hub/docs/configuration.md).

---

## Error Format

All non-WebSocket error responses return:

```json
{"error": "descriptive error message", "code": "optional_machine_readable_code"}
```

`error` is always present. `code` is optional and carries a machine-readable
discriminator for the few answers a client must branch on rather than render —
today only `password_change_required` (see the `401` / `403` row below). A client
must treat a missing `code` as "no discriminator" and must not rely on the `error`
text being stable. The gated-account answer additionally sets `message`, so the
body is `{"error": "forbidden", "code": "password_change_required", "message": "..."}`.

This includes the answers the router itself generates — a path no route matches
(`404`) and a registered path requested with the wrong method (`405`, with the
allowed methods in `Allow`). A `405` carries `"error": "method not allowed"`.

| HTTP Status | Meaning |
|-------------|---------|
| `400` | Bad request (invalid JSON, missing required fields, unsupported query parameter values). |
| `401` / `403` | Mostly issued by the ingress layer. The hub issues them itself for local accounts: `401` on a failed `POST /api/v1/auth/login` or a wrong current password, and `403` with `"code": "password_change_required"` while an account still holds a password it did not choose (see [Local accounts](#local-accounts)). |
| `404` | Resource not found. Also the answer to *any* resource-scoped access denial: a caller who cannot read or write one specific resource — it was deleted, belongs to a group they are not in, or never existed — gets `404` with the same body shape, so the three are indistinguishable (like the events routes). Group, admin and plugin-permission refusals stay `403`. |
| `405` | Method not allowed on this route. |
| `409` | Conflict (resource already exists; deletion blocked by references; sync already running). |
| `500` | Internal server error. |
| `502` | Upstream backend (Prometheus, Forgejo) or the hub's database returned an error or was unreachable; also `POST /api/v1/llm/check` when the provider probe failed (see [LLM](#llm)). |
| `503` | A dependency this panel needs is not configured. The body's `error` field names it — the hub's database, or Prometheus for raw PromQL — and the console shows that text under the panel's own heading. |

## Authentication

The API supports the following authentication methods. See
[Access Control](access-control.md) for the full authorization model
(groups, roles, visibility rules).

### OIDC (interactive)

Browser-based authentication via the configured OIDC provider. API requests carry a standard
`Authorization: Bearer <jwt>` header. The OIDC middleware validates the
token against the configured issuer and audience.

### Local authentication

Available when the hub runs with `HUB_AUTH_MODE=local` or `HUB_AUTH_MODE=oidc+local` (the
break-glass path of a coexistence install; see
[configuration.md](../services/hub/docs/configuration.md)). Local users authenticate with a
username/password and receive a stateless session JWT (12h TTL) used as a `Bearer` token.
Passwords are never stored in plain text and never appear in API responses. See
[Access Control](access-control.md) for the local-user authorization model.

#### POST /api/v1/auth/login

Exchanges credentials for a session token. Rate-limited per IP and per username. Returns a
generic `401` for any failure (unknown user, wrong password).

**Request:**
```json
{"username": "alice", "password": "secret123"}
```

**Response:** `200 OK`
```json
{
  "token": "<jwt>",
  "expiresAt": "2026-10-19T18:00:00Z",
  "user": {"sub": "local:alice", "username": "alice", "isAdmin": false}
}
```

#### POST /api/v1/auth/logout

Stateless no-op (`204 No Content`) for API symmetry: the client discards its token. To actually
revoke sessions, use `sign-out-all` or change the password.

#### PUT /api/v1/auth/password

Changes the caller's own password (local accounts only). Requires knowledge of the current password.

**Request:**
```json
{"current": "secret123", "new": "newsecret456"}
```

**Response:** `200 OK` — `"status": "ok"`. A wrong `current` password yields `401` and does **not**
invalidate existing sessions.

#### POST /api/v1/auth/sign-out-all

Bumps the caller's token version, immediately invalidating **every** local session JWT issued for
that user — including the one making this call (`200 OK`). The next request with any old token gets
`401`; re-login via `/auth/login` restores access.

#### GET /api/v1/auth/password-policy

Returns the effective local-auth password policy (authenticated, any user) so the console can render
matching hints on all password forms: `{"minLength": 8, "maxLength": 128, "requireCharacterClasses": []}`.
The enforcing component is the source of truth; `requireCharacterClasses` lists the configured
classes (`lower`, `upper`, `digit`, `symbol`) and is `[]` when none are required. Configured via
`HUB_LOCAL_PASSWORD_*` — see [configuration.md](../services/hub/docs/configuration.md).

#### Session invalidation (token versioning)

Each user carries a `token_version` counter embedded as a claim in every issued JWT. The auth
middleware compares the claim against the stored value on every request; a mismatch means `401`.
The counter is bumped automatically on any password change or admin reset
(`PATCH /api/v1/users/{id}` with a `password` field) and explicitly by `sign-out-all`. A password
change or reset therefore logs out **all** of that user's local sessions immediately — in
`oidc+local` mode exactly as in `local` mode, so a coexistence install cannot opt out of
revocation. OIDC tokens and user tokens (`/api/v1/user-tokens`, which have their own revocation)
are unaffected.

### User tokens (programmatic)

Personal access tokens prefixed with `ainsel_`. Created via
`POST /api/v1/user-tokens`. A token grants the same permissions as the
owning user.

```
Authorization: Bearer ainsel_abc123...
```

### Local accounts

With `auth.mode: local` the hub authenticates users itself. These endpoints are
registered only in that mode.

| Endpoint | Notes |
|----------|-------|
| `POST /api/v1/auth/login` | `{"username", "password"}` → session JWT (`HS256`, ~12h) plus the user. Unauthenticated. |
| `GET /api/v1/auth/me` | Current identity: `sub`, `email`, `username`, `roles`, `mustChangePassword`. |
| `PUT /api/v1/auth/password` | `{"current", "new"}` — requires proving the current password. Clears `mustChangePassword`. |
| `POST /api/v1/auth/logout` | Best-effort; the JWT is stateless, so the client simply discards it. |

An account whose password was set by someone else — the bootstrap `admin`, an
admin-created user, or an admin reset — carries `mustChangePassword: true` and is
gated: every other `/api/v1` endpoint answers `403`

```json
{"error": "forbidden", "code": "password_change_required", "message": "password change required"}
```

until the password is changed through `PUT /api/v1/auth/password`. The gate reads
the flag from the database on each request, so it lifts on the first call after a
successful change — no re-login. It applies to local subjects only: an OIDC token
is never gated. A personal access token (`ainsel_…`) resolves to its owning user,
so a token created by a flagged account is gated as well — change the password
before scripting against a freshly bootstrapped `admin`.

### Internal service auth

Service-to-service calls use a shared secret via the `X-Internal-Token`
header, scoped to `/api/internal/*` endpoints only.

---

Source of truth: [`services/hub/internal/api/server.go`](../services/hub/internal/api/server.go).
