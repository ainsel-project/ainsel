# pi-ainsel-runner

The pi extension that runs the ainsel agent's event loop. This replaces
the previous `runner.js` Node process — there is no longer a wrapper
spawning pi; pi is the only process in the pod, and this extension
drives it.

## What it does

On `session_start`:

1. Reads `AGENT_NAME`, `HUB_URL`, `HUB_INTERNAL_VALIDATE_SECRET`, and
   `AINSEL_TASK_ID` from the environment.
2. Starts a Prometheus metrics server on `:9090/metrics`.

For the one task its Job was created for (no poll loop, no claim — the row
stays `pending` until the run acks it):

1. Fetches the task via `GET /api/internal/agents/{name}/tasks/{AINSEL_TASK_ID}`.
2. Extracts an `EventContext` from the task headers and payload (see
   [Event Type Derivation](#event-type-derivation) below).
3. Sets `AINSEL_EVENT_*` env vars on the process so the `ainsel-tools`
   extension can populate the toolio request envelope's `context` field
   for tool calls.
4. Calls `pi.sendUserMessage(...)` with a structured `<event>...</event>`
   block + a "Handle the … on …" nudge.
5. Awaits `agent_settled` (the whole agent run, not the first `turn_end`) so
   the turn completes.
6. ACKs (`POST .../tasks/{id}/ack`) or NACKs (`POST .../tasks/{id}/nack`)
   the task via the hub REST API and exits; the Job owns retries.

## Task Headers

Each task delivered by the hub carries a `headers` map. The runner uses
these headers to determine the event type and build the agent prompt.

| Header | Purpose | Example Values |
|--------|---------|----------------|
| `type` | Canonical event type, set by the hub for **all** event sources | `issues`, `push`, `cron`, `chat.message` |
| `X-Trigger-Name` | Name of the trigger that matched | `develop-on-assign` |
| `X-Invocation-ID` | Unique invocation ID for tracking | `inv-1a2b3c4d` |

The original webhook headers (`X-Forgejo-Event`, `content-type`, etc.)
are also passed through for informational purposes, but the runner does
not inspect them — all platform normalization happens in the hub.

### Event Type Derivation

The runner reads the `type` header and combines it with the `action`
field from the webhook payload to produce a compound event type:

| `type` header | `action` from payload | Result |
|---------------|----------------------|--------|
| `issues` | `opened` | `issues.opened` |
| `pull_request` | `assigned` | `pull_request.assigned` |
| `push` | *(none)* | `push` |
| `cron` | *(none)* | `cron` |
| `chat.message` | *(none)* | `chat.message` |

### Special Event Types

| Type | Behaviour |
|------|-----------|
| `chat.message` | Builds a chat prompt; agent replies via `mcp__chat__send_reply`. A run with no successful `send_reply` call (counted from `tool_execution_end`; blocked or failed calls do not count) is nacked with a clear reason instead of acked (issue #441) |
| `cron` | Builds a prompt from `data.prompt`; no forge target |

## Runs that end with their work undone

pi settles without an error on some runs that did not finish. The runner nacks
these instead of acking them, so they are retried after the nack backoff and
show as failed with the reason:

| Run ended with | Nack reason |
|---|---|
| a reply cut off at the output token limit (`stopReason: length`) | `model reply was cut off at the output token limit (<n> tokens)` |
| a tool call the model wrote as text (`[TOOL_CALLS]name[ARGS]{…}`) | `model wrote a tool call as text instead of calling it: <name>` |
| two or more MCP tool calls, all failed (e.g. an expired credential) | `all <n> MCP tool calls failed` |

Only the last reply counts, so a run that recovered is acked. A `chat.message`
run whose reply was delivered is always acked: a retry would answer twice.

A retry starts the task over. Work done before a cut-off reply may be repeated,
as with any other nacked run.

## Authentication

The runner authenticates all hub API calls with the `X-Internal-Token`
header, using the value from the `HUB_INTERNAL_VALIDATE_SECRET`
environment variable (platform-managed: the agent-operator injects it
from the chart's shared `auth.internalValidateSecret`).

## Environment

| Var | Required | Purpose |
| --- | --- | --- |
| `AGENT_NAME` | yes | Logical agent name (used in hub API paths) |
| `HUB_URL` | yes | Hub backend base URL (e.g. `http://ainsel-hub:8080`) |
| `HUB_INTERNAL_VALIDATE_SECRET` | yes | Shared secret for `X-Internal-Token` header |
| `AINSEL_LLM_MODEL` | yes | Model identifier; reported in token metrics. The legacy alias `OLLAMA_CLOUD_MODEL` is read as a fallback for one release (issue #96); there is no default |
| `AINSEL_LLM_PRICED` | no | Set by the agent-operator: `"true"` when the model has a price (`spec.llm.cost` is set — including an explicit all-zero price — or the provider is one of pi's built-ins, whose own catalog supplies the rates), `"false"` when it has none. With `"false"` the runner omits `costUsd` from conversation rows and raises no `agent_cost_usd_total` series, so unpriced usage reads as "not reported" instead of a measured `$0.00` (issue #339) — the declaration suppresses pi's computed zero only, never a non-zero figure pi got from a rate it does have. Unset or unparseable values read as priced (fail open), so a new runner against an old operator keeps reporting what it reports today. A figure pi marks `usage.cost.totalFromProvider` — billed by the provider — always rides through, whatever the declaration says |
| `NAK_DELAY_MS` | no | Base NACK backoff in ms. The hub doubles it per recorded attempt of the task and caps the result at 30 minutes, so this is the first retry's wait rather than a fixed one (default `60000`) |
| `TURN_TIMEOUT_MS` | no | Maximum time in ms to wait for a single LLM turn before aborting and nacking (default `600000`, i.e. 10 minutes). The nack message is `Turn timed out after <n>ms` — a stable phrase the hub matches on (`TURN_TIMEOUT_MARKER` in `src/config.ts`, pinned by the hub's Go test): the attempt's own invocation closes as `timeout`, and a retry that later completes leaves the task `success` but flagged `timedOut` in the console (#392). Do not reword it without changing the hub in the same release |
| `TURN_SETTLE_TIMEOUT_MS` | no | Maximum time in ms to wait for an aborted turn to settle before proceeding (default `10000`, i.e. 10 seconds). Backstop only — after `ctx.abort()` the run should settle in milliseconds. |
| `TOOL_RESULT_MAX_CHARS` | no | Per-text-block character cap for toolResult transcript content (default `16000`). Oversized blocks are truncated with head+tail retention and a `[truncated N chars]` marker. Read lazily at call time. |
| `EVENT_DATA_MAX_CHARS` | no | Character cap for the raw event payload inlined into the prompt as `<event-data>` (default `16000`). Truncated with the same head+tail marker. Read lazily at call time. |
| `POST_TIMEOUT_MS` | no | Per-request timeout in ms for the conversation POSTs to the hub (default `10000`, i.e. 10 seconds). Node `fetch` has no default timeout; without this a stalled hub connection could delay the ack indefinitely. |
| `AINSEL_TASK_DIR` | no | Set by the operator on per-task Jobs: a directory shared with the pod's sidecars. The runner writes its PID to `<dir>/agent.pid` so the sidecars end with the task instead of holding the pod Running. |

## Metrics

The runner exports Prometheus metrics on `:9090/metrics`:

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `agent_tokens_used_total` | Counter | `agent`, `repo`, `org`, `event_type`, `token_type`, `model` | Total tokens consumed by the agent |
| `agent_cost_usd_total` | Counter | `agent`, `repo`, `org`, `event_type`, `model` | Total USD cost incurred by the agent, from pi's `usage.cost.total` |

`token_type` is one of `input`, `output`, `cache_read`, `cache_write`. Pi reports
prompt-cache traffic separately from billable input — `usage.input` excludes it and
`usage.totalTokens` is the sum of all four — so each component gets its own series.
Summing only `input` and `output` under-reports what the model actually processed by
the whole cached volume, which in an agent loop is usually the large majority of the
prompt.

A component is published whenever pi reports it as a finite non-negative
number — including 0 — and only absent, negative or non-numeric values are
dropped. A reported `cached_tokens: 0` therefore reaches Prometheus as a
0-valued `cache_read` series: presence of a series means "the provider
reports cache figures", and its absence means "not reported" — two different
facts the hub distinguishes (issue #75). Use
`cache_read / (input + cache_read + cache_write)` as the cache hit rate when
checking whether prompt caching is actually working.

`agent_cost_usd_total` follows the same presence rule (issues #75 and #339). Note
that pi itself has no "unpriced" state: a model whose `models.json` entry carries
no cost block still gets `usage.cost.total = 0`, computed from rates of zero. The
operator therefore declares pricing to the runner via `AINSEL_LLM_PRICED`; with
`"false"` the runner reports no figure and raises nothing — "not reported" —
while a priced model that costs nothing raises `0`, a measured free run. The hub
reads the two apart. Only pi's arithmetic zero is suppressed: a non-zero figure
is a rate pi actually found, so it is reported even for a model the operator
declared unpriced — the same reasoning that lets a provider-billed figure
(`totalFromProvider`) through.

Usage is booked from every LLM call pi reports, not only from assistant messages:
`message_end` (any message that carries `usage`, which pi also types on tool results),
`session_compact`, and `session_tree`. The last two are one-shot completions — pi
summarises a compaction or a discarded branch with a direct call that never appears as
a message — and a compaction prompt is the whole conversation, so it is the largest
single prompt a run makes. Those completions also write a `task_conversations` row with
`role: "system"` and `stopReason` `compaction` or `branch_summary`, because the hub
reads its own rows in preference to these counters (see docs/observability.md); a
counter-only fix would leave them invisible in the console. They carry no model of their
own, so they are labelled with `AINSEL_LLM_MODEL` — the model the run summarises with
(the legacy `OLLAMA_CLOUD_MODEL` alias is accepted while the dual-write window is open).

## Module layout

The runtime is split under `src/`, one concern per module, and the import
graph is a one-directional DAG. A module may import only rows above it:

| Module | Owns |
| --- | --- |
| `pi-types.ts` | Structural `PiUsage` / `PiMessage` / `PiContentBlock` types (no runtime code) |
| `logging.ts` | `logInfo` / `logError` |
| `config.ts` | Every env tunable, read lazily through one `envInt` |
| `redaction.ts` | `redactSecrets` and its memoized secret set |
| `caps.ts` | `truncateWithMarker` / `capToolResultContent` (calls redaction *before* truncating) |
| `event-context.ts` | `EventContext` extraction and the subject labels derived from it |
| `prompt.ts` | The `<event>` user-message body |
| `usage.ts` | The Prometheus counters, the usage predicates, the metrics server |
| `conversation.ts` | `toConversationPayloads` (the hub row shape) |
| `hub-client.ts` | `ackTask` / `nackTask` / `postTaskLog` / `postTaskMessages` / `reportConversation` |
| `turn-tracker.ts` | Turn generations, captured messages, `evaluateTurnOutcome` |
| `invocation.ts` | Per-task `AINSEL_EVENT_*` / `AINSEL_INVOCATION_ID` env scoping |
| `pidfile.ts` | The sidecar PID announcement |
| `task-loop.ts` | `processTask` / `runOneShot` / `registerUsageEvents` — the only module that exits |
| `index.ts` | Registers the extension: the `pi.on` handlers and the `started` guard |

Two invariants the split exists to make visible: `tokenCounter` /
`costCounter` are constructed at module scope in `usage.ts` and nowhere else
(`prom.Counter` throws on a duplicate registration), and `caps.ts` must call
`redactSecrets` before truncating so a secret can never straddle the head/tail
window.

Each module has a matching `src/<module>.test.ts`, so a failure names the
concern that broke. `npm test` runs them (a `src/**/*.test.ts` glob — Node 24's
test runner does not accept the bare directory); `npm run
typecheck` runs `tsc --noEmit` over the modules — pi loads them through jiti,
which strips types without checking them, so that command is the only thing
between a type error and a runtime crash. Tests are excluded from typecheck;
they exercise the runtime contract, not the type surface.

## Why an extension, not a separate Node process

Pi already provides:

- a long-lived process lifecycle (in `--mode rpc`)
- `pi.sendUserMessage(content)` to start a turn programmatically
- `session_start` / `session_shutdown` hooks for setup / teardown
- a structured logging convention (JSON to stdout)
- abort / signal propagation
- the ability for one extension (`ainsel-tools`) to register tools the
  LLM uses during a turn

A separate runner.js reimplemented the lifecycle and event loop poorly.
Following pi's
["External integrations (file watchers, webhooks, CI triggers)"](https://pi.dev/docs/latest/extensions#examples-reference)
example pattern keeps the entire runtime inside pi, where its lifecycle
primitives are first-class.

## Secret Redaction

Before any transcript content is sent to the hub, the runner redacts
all environment variable values that could be secrets. This is a
defense-in-depth control: even if an LLM echoes a credential or a tool
result contains one, the hub never receives it.

**How it works:**

1. On first use, the runner collects all `process.env` values.
2. Values are excluded from redaction if:
   - The variable name is in a denylist of known non-sensitive vars
     (`AGENT_NAME`, `HUB_URL`, `AINSEL_LLM_MODEL`, `PATH`, `HOME`, etc.)
   - The variable name starts with `AINSEL_EVENT_` (per-task context vars)
   - The value is shorter than 8 characters (avoids corrupting common
     short strings like booleans, ports, or single words)
3. Every remaining value is replaced with `***` in the serialized
   `content` of each conversation payload. Both the raw value and its
   JSON-escaped form are replaced (covers secrets containing `"`, `\`, etc.).
4. The secret set is computed once per pod lifetime (memoized).

**Failure mode:** The control fails *closed* — a new secret env var is
automatically covered without code changes. The worst case is
over-redaction of a non-secret value (a cosmetic transcript blemish,
not a breach).

## Caveats

- **Tool-result transcript content is size-capped.** Each text block in a
  `toolResult` message is capped at `TOOL_RESULT_MAX_CHARS` (default 16 000)
  characters using head+tail retention (75% head / 25% tail) with a
  `... [truncated N chars] ...` marker. Non-text blocks (images, etc.) are
  reduced to `{ type }`. A per-message safety net (`max(128 000, 8 × block
  cap)`) bounds the final serialized string. Caps are in JS string length
  (UTF-16 code units); JSON escaping can expand the final byte size somewhat.
- **Sequential only.** The `AINSEL_EVENT_*` env-var injection is
  process-global; concurrent event handling would race. This is fine
  because pi has only one active conversation per session.
- **`session_start` runs the loop in the background**, not awaited, so
  pi can finish startup. Loop errors are logged but don't crash pi. There is
  no retry loop in the process: a failed task fetch exits `1` and a task in
  the hub's nack backoff exits `0`, so the Kubernetes Job — not the runner —
  decides when the next attempt happens.
- **Conversation history is stripped between events.** The `context`
  hook trims messages before the latest `<event>` block so each turn
  starts fresh.
