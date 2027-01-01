# AInsel MCP Server

> **Intended use:** connect the AInsel MCP server to a **local agent** —
> Claude Code, Claude Desktop, an IDE plugin, or any other MCP-capable
> client running on your own machine — and use that agent to **control
> AInsel and ask it questions**: inspect triggers and connectors, list
> and update agents, read personas and skills, watch invocations, costs,
> logs, and platform health. The MCP server is the control surface for
> the platform; your local agent is the operator behind it.

The server lives in [`services/mcp/`](../services/mcp/). It speaks the
[Model Context Protocol](https://modelcontextprotocol.io) streamable
HTTP transport on `/mcp` and exposes a single, uniform tool surface that
proxies to the hub backend. It stores no state of its own — every tool
call is a typed read or write against the hub's REST API (and, for
observability, against the hub's database and, when configured, Prometheus).

## Why a local agent?

AInsel's normal event loop is fully automated: webhooks arrive, the hub
matches triggers, agents run, artifacts appear back in the source
system. Administrators don't need to drive that loop — they configure it
once. The MCP server is for the **operations** side: the moments when a
human (or a human-with-an-agent) wants to look at the running system and
change it.

You _could_ read the same data from the hub REST API or the operations
console by hand. But the platform has dozens of resources (agents,
triggers, cron triggers, connectors, personas, skills, agent images,
MCP servers, GitHub apps, invocations, token usage, errors, logs,
metrics) and the relationships between them are what matter — "which
triggers fire for this agent?", "what did the last invocation cost and
did it error?", "is this connector healthy?". An agent with the full
tool surface can answer those in one turn by composing a few tool calls,
and can also make changes (update an agent's model, create a trigger,
edit a persona) without you reaching for `kubectl` or the web UI.

That is the intended workflow: **you point a local MCP client at the
AInsel MCP server, and the agent becomes your operations assistant for
the platform.**

## Connecting a local agent

The server is a standard MCP streamable HTTP endpoint. Any MCP-capable
client works. The two most common are Claude Code and Claude Desktop.

### Claude Code

Add the server to your Claude Code MCP configuration (project
`.mcp.json` or user config):

```json
{
  "mcpServers": {
    "ainsel": {
      "type": "http",
      "url": "https://your-ainsel-domain.example.com/mcp"
    }
  }
}
```

The endpoint accepts an OIDC access token or an `ainsel_` personal token.
Configure the client's bearer-token header, or configure a pre-registered
public client at your IdP when the tool supports interactive OAuth. With
`mcp.externalUrl` set, RFC 9728 metadata advertises the real authorization
server. OAuth client registration belongs to that provider: AInsel does not
expose a synthetic Dynamic Client Registration endpoint.

### Claude Desktop

Claude Desktop supports streamable HTTP servers in its MCP config
(`claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "ainsel": {
      "type": "http",
      "url": "https://your-ainsel-domain.example.com/mcp"
    }
  }
}
```

Restart Claude Desktop and the `ainsel` tools appear as
`mcp__ainsel__<tool>` (for example `mcp__ainsel__list_triggers`).

### Any other MCP client

Point the client at the streamable HTTP endpoint:

```
URL:     https://your-ainsel-domain.example.com/mcp
Method:  POST
Auth:    Bearer <OIDC access token>   (or an ainsel_ user token, see below)
```

The server advertises tool capabilities and lists all tools on the
initial handshake. Each tool call is one `tools/call` request with a
JSON `arguments` object.

## Authentication

The `/mcp` endpoint is protected. Two token types are accepted:

1. **OIDC access token (JWT).** The default path for interactive local
   agents. The server validates the JWT against the configured OIDC
   issuer's JWKS and requires `OIDC_AUDIENCE` in the `aud` claim.
   Opaque access tokens and token introspection are not supported. The
   discovery issuer must exactly match `OIDC_ISSUER`, including a trailing
   slash, and userinfo claims are used only when `sub` matches the JWT.
   Public clients use authorization-code flow with PKCE at the configured
   provider. Set `mcp.externalUrl` to enable protected-resource metadata at
   `/.well-known/oauth-protected-resource<resource-path>` (plus a root alias).
   Expose that path through your ingress. The `401` bearer challenge links
   to the metadata, whose `authorization_servers` contains the actual issuer.
   Clients need preregistration or DCR support supplied by that provider.

2. **`ainsel_` user token.** A long-lived personal token prefixed with
   `ainsel_`, issued from the operations console. The server forwards
   these to the hub's internal validate endpoint (cached for 60s) and
   resolves them to a user identity. Use this for headless clients or
   scripts that can't run a browser OAuth flow.

Requests with no `Authorization` header, or with an invalid token,
get `401` with a `WWW-Authenticate: Bearer` challenge. The health
endpoint (`/health`) is unauthenticated.

Required server-side env vars (set by the Helm chart):

| Var | Purpose |
|-----|---------|
| `OIDC_ISSUER` | Exact OIDC issuer URL from provider discovery |
| `OIDC_AUDIENCE` | Required token audience; falls back to legacy `OIDC_PROJECT_ID`, then `OIDC_CLIENT_ID` |
| `OIDC_CLIENT_ID` | Public client ID; default audience when no audience/project ID is set |
| `OIDC_SCOPES` | Space-separated scopes advertised to MCP clients |
| `OIDC_SIGNING_ALGS` | Comma-separated signing algorithm allowlist; default `RS256` |
| `OIDC_ROLES_CLAIM` | JWT role/group claim; default `groups` (legacy Zitadel variables keep `urn:zitadel:iam:org:project:roles`). Exact claim key first, then dotted nested path; informational, not hub permissions |
| `MCP_RESOURCE_URL` | Public MCP URL; enables RFC 9728 metadata and bearer challenge link |
| `INTERNAL_VALIDATE_SECRET` | Shared secret with the hub for `ainsel_` token validation |

The signing allowlist supports `RS256`, `RS384`, `RS512`, `PS256`, `PS384`,
`PS512`, `ES256`, `ES384`, `ES512`, and `EdDSA`. `HS*`, `none`, and unknown
algorithms fail startup. Configure the same audience and signing allowlist
on MCP and the hub, since MCP forwards bearer tokens to the hub. For
Authentik, use the per-provider issuer and an asymmetric signing key; for
Zitadel, enable JWT access tokens and retain the project audience/scope.
See [OIDC deployment configuration](deployment.md#oidc-organization-sso)
for public PKCE client setup, refresh-token scopes and claim mappings.

## What you can do with the agent

Once connected, the agent can both **ask questions about** the platform
and **control** it. Below is the full tool surface, grouped by area.
Read tools are safe to call freely; mutation tools change platform state
and should be used deliberately.

This table is the tool surface of record. It is kept in step with the code by the
spec, not by a checker: every operation in
[`openapi/hub.yaml`](../openapi/hub.yaml) names its MCP tool via `x-mcp-tool` or
records why it has none via `x-mcp-not-exposed`, and CI fails when the spec and the
registered tools disagree (see
[`api-reference.md`](api-reference.md), "Spec parity" below, and
`.agent/skills/development/add-mcp-tool.md`, whose last step adds this table's row).
No check compares the table itself against the spec — a tool that lands without a
row here is a review miss, not a test failure.

> This server is for **you** — a human at a laptop or a console operator. AInsel's
> own agents do not get it. They get a separate, read-only plane served by the hub
> at `/api/internal/agent-mcp`, which mounts the read half of this list and no
> mutation at all: an agent may read that a trigger is paused, but cannot pause
> one. That split is what keeps an agent from changing the platform it runs on —
> see
> [`administrator-guide.md`](administrator-guide.md#plugins).

Write tools accept secrets (a provider API key, a secret `env` value) and never
put them back into a result or an error string — the hub's read shapes mask
them, and no tool echoes a request body into its error text. The single
exception is `create_connector`, whose hub response carries the generated
webhook signing secret once, because that is the only time the hub ever reveals
it (see [Connectors](#connectors)).

### Workflows & agents

| Tool | Mode | What it answers |
|------|------|-----------------|
| `summarize_workflows` | read | Agent-centric joined view: every agent with its triggers, connector, event type, filters, tools, MCPs. Orphaned triggers listed separately. |
| `list_agents` | read | All agents and their status. |
| `get_agent` | read | One agent: config, persona, pod state. |
| `update_agent` | write | Update any agent field the hub's `PUT /api/v1/agents/{name}` accepts: `display_name`, `description`, LLM config (`model`, `max_turns`, `temperature`, `context_window`, `max_output_tokens`, `vision`, `model_license`), `image`, `persona_id`, `enabled_tools`, `skills`, `mcp_servers`, `env`, `replicas`, `working_hours`, `memory`, and provider API keys (`openai_api_key`, `anthropic_api_key`, `custom_provider_url`, …). Omitted arguments are unchanged; present ones are applied — `skills: []` clears, `working_hours: {}` clears the window, `replicas: 0` stops task delivery. A secret `env` entry resent as `{name, value: "", secret: true}` keeps its stored value; secrets are never returned. The agent ID is immutable; renaming never recreates the agent or its channel. |
| `create_agent` | write | Create an agent: display `name`, `groupId`, `image`, `model` + `provider` (required), plus optional `description`, LLM overrides, `persona_id` or `persona_text` (inline instructions become a persona owned by the agent), `enabled_tools`, `skills`, `mcp_servers`, `env` (secret entries need a non-empty value on create), `replicas`, `working_hours`, `memory`, and provider API keys. The hub assigns the `a-`-prefixed agent ID and returns it. |
| `delete_agent` | write | Delete an agent — final: pods, task queue and the agent's owned persona go away. Externally managed agents (`managedBy`) are refused with 409. |

### Triggers

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_triggers` | read | All triggers with agent/connector bindings and filters. |
| `get_trigger` | read | One trigger: filters and routing. |
| `create_trigger` | write | Create a trigger binding a connector + agent with optional event filters. |
| `update_trigger` | write | Update a trigger (name, agentRef, connectorRef, filters). Pass `[]` to clear filters. |
| `delete_trigger` | write | Delete a trigger by ID (display names are not resolved). |

Filters are a JSON array of `{field, op, value}` objects. The `type`
field is derived from the `X-Forgejo-Event` / `X-Github-Event` header,
e.g. `[{"field":"type","op":"eq","value":"issues"},{"field":"action","op":"eq","value":"opened"}]`.

### Cron triggers

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_cron_triggers` | read | All cron triggers: schedule, agent binding, status. |
| `get_cron_trigger` | read | One cron trigger: schedule, prompt, agent binding, validation status. |
| `create_cron_trigger` | write | Create a cron trigger (5-field cron expression, prompt delivered verbatim to the agent on each fire). |
| `update_cron_trigger` | write | Update a cron trigger (empty string clears `prompt`/`agentRef`). |
| `delete_cron_trigger` | write | Delete a cron trigger by ID (display names are not resolved). |

Schedule is a standard 5-field cron expression in the hub's local time
(default UTC). Numbers only — named days (`sun`/`mon`) are not
supported. Example: `"0 9 * * 1-5"` fires at 09:00 on weekdays.

### Connectors

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_connectors` | read | All connectors and their status. |
| `get_connector` | read | One connector: configuration and health. |
| `create_connector` | write | Create a webhook connector (`name`, optional `groupId` and `signature_header`). The hub assigns the `c-`-prefixed id, generates the HMAC signing secret and returns it **once** in this result as `webhookSecretValue`. |
| `update_connector` | write | Update a connector. The hub's update accepts `display_name` and `disabled` and nothing else, so these are the only two fields; omitted arguments are unchanged. The connector ID and webhook endpoint are immutable; renaming never recreates the connector or its channel. |
| `delete_connector` | write | Delete a connector by id. Final: the endpoint and its stored signing secret go with it. Refused with 409 while the connector is externally managed (`managedBy`). |

The hub has one connector kind, the generic webhook receiver: an inbound
`/webhooks/<id>` endpoint whose events are verified against an HMAC the hub
generates. Forgejo and GitHub arrive as **plugins**, not as connector kinds, and
a connector a plugin stamped (`managedBy`) refuses these writes with 409.

`create_connector` is the one place a secret crosses into a tool result: the
signing HMAC is generated by the hub and returned exactly once, in the create
response — the documented contract the console uses to show the operator the
value to paste into the source. Every read (`list_connectors`,
`get_connector`, `update_connector`) masks it. Nothing else in the tool surface
returns it, and there is no MCP tool for the hub's rotate-secret route, so a
lost value means rotating from the console.

### Channels

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_channels` | read | Every event stream with its traffic counts. |
| `get_channel` | read | One channel plus every subscription touching it. |
| `list_channel_subscriptions` | read | All edges at once: trigger-owned and bridge-owned. |
| `get_channel_events` | read | A channel's timeline — births plus what was transferred in. |
| `create_channel` | write | Create a custom grouping channel. |
| `update_channel` | write | Rename or re-describe a custom channel. |
| `delete_channel` | write | Delete a custom channel (refused while subscriptions are attached). |
| `attach_channel_bridge` | write | Transfer one channel's events into another. |
| `detach_channel_bridge` | write | Remove a bridge between two channels. |

A channel is the stream events are born in: one per connector, one per
agent (its inbox), plus custom grouping channels. Connector and agent
channels are provisioned from their registry and cannot be created or
renamed through these tools.

`name` accepts a channel id, a display name, an entity ref (the entity's
CR name — `c-…` for connectors, `a-…` for console-created agents), or the
qualified `kind:ref` form (`connector:c-1a2b3c`, `agent:a-3f9a2b`). A
label that names both a connector stream and an agent inbox is reported
as ambiguous with the candidate ids listed rather than guessed.

### Agent images (runtimes)

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_agent_images` | read | Agent runtimes available in the platform, with their tools and supported models. |
| `get_agent_image` | read | One agent image: tools, models, reference name. |
| `create_agent_image` | write | Register a new agent runtime (displayName, imageURL, optional description/env). Env entries are `{name, value, secret?}`; a secret entry requires a non-empty value on create. |
| `update_agent_image` | write | Update an agent image (displayName, imageURL, description, env, env_patch, tools). `env` replaces the full list (`[]` clears it); `env_patch` upserts entries by name and removes nothing. The two are mutually exclusive. |
| `delete_agent_image` | write | Delete an agent image. Fails with a conflict if any Agent references it. |

Env entries are `{name, value, secret?}`. The API never returns secret values (they read back as `""`), so a resent secret must be sent as `{name, value: "", secret: true}` to keep the stored value — `update_agent_image` stamps that flag automatically for `env`, and `env_patch` applies the same keep-on-empty rule. Rotating a secret sends a non-empty `value` and keeps it secret unless `secret: false` is sent explicitly, which declassifies it; removing a variable drops it from the full `env` list.

### Personas

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_personas` | read | Personas registered with the hub (metadata only). |
| `get_persona` | read | Full persona by id, including the current version's text. |
| `list_persona_versions` | read | Version history for a persona, newest first (metadata only). |
| `get_persona_version` | read | A specific historical version, including its text. |
| `create_persona` | write | Create a persona (name, optional description, text). Returns the created persona with its id. |
| `update_persona` | write | Update a persona's name/description/text. Updating text creates a new version. |
| `delete_persona` | write | Delete a persona. Fails if active agents reference it. |

### Skills

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_skills` | read | Skills registered with the hub (metadata only). |
| `get_skill` | read | One skill by id (slug), including its Markdown body. |
| `create_skill` | write | Create a skill (id slug, name, optional description/body). |
| `update_skill` | write | Update a skill's name/description/body. Omitted fields preserved. |
| `delete_skill` | write | Delete a skill. Fails with 409 if referenced by any agent image. |
| `list_skill_assignments` | read | The agents that select a skill (`{"items": [{agentName, agentId}]}`) — who a body change or a delete reaches. |
| `assign_skill_to_agent` | write | Add a skill to one agent's `spec.skills` (`id`, `agent`). Idempotent. Authorised on the **agent** (`agents:write`), not the skill — it is a write to the agent, never to its image. |
| `remove_skill_from_agent` | write | Remove a skill from one agent's selection. Idempotent; the skill itself is kept. Same authorisation as the assignment. |

### MCP servers

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_mcp_servers` | read | MCP servers in the registry: URLs and the tools each exposes. |
| `get_mcp_server` | read | One MCP server entry: URL, transport, tool names, non-secret auth config. |
| `create_mcp_server` | write | Register an MCP endpoint (`name`, `url`; optional `display_name`, `description`, `token_from_env`, `groupId`). Metadata only — it never deploys anything. |
| `update_mcp_server` | write | Update a registry row (`display_name`, `description`, `url`, `token_from_env`). Omitted arguments are unchanged: the hub's update replaces the whole row, so the tool reads the row first and resends what you did not pass. `url` cannot be cleared; `description`/`token_from_env` clear on `""`. The row name cannot be renamed. |
| `delete_mcp_server` | write | Delete a registry row by name. Final. Refused with 409 while an AgentImage still attaches the row (the 409 names the images) or while the row is externally managed. Optional `force=true`: an admin caller may delete a plugin-owned row despite its stamp (hub-enforced, audited); other managers keep the 409. |

A registry row is not inert metadata: agent pods dial the `url` directly, so it
must be reachable from inside the cluster — a public-only or ingress-blocked URL
is accepted by `create_mcp_server` and breaks the pod later. `tokenFromEnv`
names the environment variable whose value is sent as the bearer; the registry
stores the name and never the value, and the operator has to inject that
variable on the AgentImage the agent runs from. The agent operator skips a token
whose variable is undefined, so the agent then connects anonymously and the
endpoint rejects it. Omit `token_from_env` for an endpoint that takes no auth.

### Groups

A group is the access-control container agents, triggers, connectors and
other resources belong to. Its **id** is the value `groupId` arguments
(`create_agent`, `create_trigger`, `create_channel`, …) expect — which is why
these tools exist: a from-scratch setup no longer needs a REST call to find or
make one. The hub does the authorization: any authenticated caller may list
and read groups and becomes the owner of a group it creates; changing a group
or its membership is owner-only, and the hub answers 403 to anyone else.
Membership is what grants access to everything the other tools create, so a
session can now stand up a resource, place it in a group and let someone at it
without a REST detour.

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_groups` | read | All groups (id, name, description). The hub returns them as a bare array with no pagination, so the tool caps the list itself and reports `truncated`/`hint`. Empty on hubs with access control disabled. |
| `get_group` | read | One group by id, with its members and roles (`{"group": …, "members": …}`). |
| `create_group` | write | Create a group (`name`, optional `description`); the caller becomes its owner and the response carries the id to use as `groupId`. Names are unique — a duplicate is refused. |
| `update_group` | write | Rename a group or change its description (`id`, then `name` and/or `description`). Omitted arguments are unchanged: the hub's PATCH writes both fields, so the tool reads the group first and resends what you did not pass; `description: ""` clears it. Owner only. |
| `delete_group` | write | Delete a group by exact id. Final: memberships and every resource's mapping to the group go with it. The resources themselves stay, but no longer belong to the group. Owner only. |
| `add_group_members` | write | Add `user_ids` with one `role` — `reader` (default), `writer` or `owner`; an existing member gets the new role. Users are added one at a time, so a failure part-way leaves the earlier ones in. Owner only. |
| `remove_group_member` | write | Remove one member by exact `user_id`. Final; 404 when the user is not a member. Owner only. |
| `get_group_resources` | read | Every resource in the group, across types (`{"items": [{resourceType, resourceName, groupId, visibility, …}]}`), filtered to what the caller may read. `include_public=true` adds public resources. Derived channels and agent-owned personas are not listed. |

### Plugins

A plugin is third-party code the platform routes events to. It is **deployed
out of band** — registering one here never creates a workload, and
unregistering one never removes it. Use is gated by two explicit admin
decisions: a permission approval and a group-access grant.

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_plugins` | read | Registered plugins: readiness, declared vs. approved permissions, group access (admin view). |
| `get_plugin` | read | One plugin: service endpoint, pinned image digest, Ready condition with reason, permissions, group access. |
| `install_plugin` | write | Register an **already deployed** plugin (id, serviceName, servicePort, imageRepository, imageDigest; optional displayName). Does not deploy it. Admin-only. |
| `uninstall_plugin` | write | Unregister a plugin. Leaves the Deployment and Service running. Admin-only. |
| `enable_plugin` | write | Resume event routing to a disabled plugin. Admin-only. |
| `disable_plugin` | write | Stop event routing without touching the workload. Admin-only. |
| `approve_plugin_permissions` | write | Approve exactly the permission set the manifest declares — anything else is rejected with the declared set. Admin-only. |
| `set_plugin_group_access` | write | Set which groups the plugin may act on behalf of; an empty array revokes all. Admin-only. |

### Plugin tools

Tools that plugins serve to operators appear here as ordinary tools of this
server, named `<pluginId>_<tool>`: the plugin id with its dashes turned into
underscores, then the plugin's own tool name. Nothing else about them differs —
they show up in `tools/list`, take the arguments their input schema describes,
and return the plugin's result. A call goes back through the hub with your own
bearer, so the plugin acts as you.

The list is not fixed at startup. The server polls the hub for the operator tool
list (every 15 s by default, `PLUGIN_TOOLS_POLL_INTERVAL`) and re-registers what
came back: tools that appeared or changed are added or replaced, tools whose
plugin was disabled or uninstalled are removed. A failed poll leaves the current
list untouched rather than emptying it. A plugin tool whose name would shadow a
built-in tool is skipped and logged at warn.

Only the operator audience is here. A tool the plugin's manifest declares
`"agent"` in `mcp.audience` is not listed and cannot be called through this
server, whatever is asked for — those tools are served to agent runtimes through
a separate hub endpoint. A tool-level failure is not a call failure: it comes
back inside the result as `isError`, the same as any other MCP tool.

### Users, tokens & audit

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_users` | read | The user registry: username, email, displayName, roles, enabled, `managedBy`. The hub's list is not paginated, so `page`/`limit` are applied MCP-side (default `limit=50`). |
| `get_user` | read | One registry user by id. Never a password, never a token. |
| `create_user` | write | Create a locally-managed user (admin-only): `username` + `password` required, `email`/`display_name`/`roles` optional. The password is sent once and no tool returns it. |
| `update_user` | write | Partial update (admin-only) — only the arguments you pass are sent. `password` resets a local password and invalidates that user's session JWTs; `enabled: false` is refused with 409 for your own account and for the last admin. `roles` replaces the whole set. |
| `delete_user` | write | Delete a registry user (admin-only). No self-deletion, last admin protected, externally managed users refused. |
| `list_user_tokens` | read | The **calling user's** personal access tokens: id, label, createdAt, lastUsedAt, expiresAt, revokedAt. Values are never listed — the hub stores only a hash. |
| `create_user_token` | write | Create an `ainsel_…` token for the calling user (optional `expires_in_days`). The value appears in this one response and cannot be retrieved again — only revoked. |
| `revoke_user_token` | write | Revoke one of the caller's tokens by id. |
| `list_auth_events` | read | The authz audit trail, newest first (admin-only): occurredAt, actorSub, eventType, target, sourceIP, outcome. Rows carry no secrets. In OIDC mode only the user-management events appear, because logins complete at the issuer. |

The hub authorizes every one of these on the forwarded bearer: the MCP server
performs no permission check of its own, so a non-admin session gets the same
403 over MCP that the same route gives over REST. Secrets follow the same rule
as connector secrets — accepted on a write, rendered by no read tool.

### Invocations & activity

| Tool | Mode | What it answers |
|------|------|-----------------|
| `list_invocations` | read | Recent invocations (optional `agent`, `trigger`, `since`, `until`, `limit`). |
| `get_invocation` | read | One invocation by id: prompt, model output, tool calls, token usage, errors. |
| `summarize_agent_activity` | read | Per-agent rollup over a window (default 24h): invocation counts by status and recent errors. Token usage and cost are not invocation fields — use `get_token_usage`. |

### Cost & errors

| Tool | Mode | What it answers |
|------|------|-----------------|
| `get_token_usage` | read | Hub-aggregated cost: token counts per agent / repository / issue / model, plus `costUsd` (0 for models without `spec.llm.cost`). |
| `get_stats` | read | Dashboard summary: agent/trigger/connector counts, healthy subset, last-hour errors, aggregate tokens. |
| `get_recent_errors` | read | Cross-agent error summary (optional `agent`, `since`, `limit`, `severity`, `source`). |

### Events (Event Queue)

| Tool | Mode | What it answers |
|------|------|-----------------|
| `get_stream_info` | read | PostgreSQL event queue stream and consumer stats (message count, lag, pending). |
| `list_recent_events` | read | Recent events on a stream, optionally filtered by subject pattern. |

### Observability

| Tool | Mode | What it answers |
|------|------|-----------------|
| `get_agent_logs` | read | Recent task logs for a specific agent. |
| `query_logs` | read | Recent task logs across the namespace. **Note:** the hub's log endpoint has no query language to pass through — it reads the hub's `task_logs` table and filters by agent, level and window. The `query` argument is accepted for compatibility but currently ignored, so it does not narrow the result. |
| `get_agent_metrics` | read | Key metrics for a specific agent: processing times, event counts, error rates. |
| `query_metrics` | read | Freeform PromQL query against Prometheus. |
| `get_platform_health` | read | Overview of the `ainsel` namespace: pod statuses, restarts, readiness, resource usage. |

## Default payload limits

MCP clients keep every tool result in conversation history, so large
responses quickly exhaust the context window. To keep sessions usable,
all read tools that return collections or logs apply **sensible default
limits** when the caller does not pass an explicit parameter:

| Tool | Default limit | Override parameter |
|------|--------------|-------------------|
| `list_agents` | `pageSize=50` | `page`, `pageSize` |
| `list_triggers` | `pageSize=50` | `page`, `pageSize` |
| `list_cron_triggers` | `pageSize=50` | `page`, `pageSize` |
| `list_connectors` | `pageSize=50` | `page`, `pageSize` |
| `list_channels` | `pageSize=50` | `page`, `pageSize`, `kind`, `since` |
| `get_channel_events` | `limit=50` | `limit`, `since`, `match`, `subject` |
| `list_agent_images` | `pageSize=50` | `page`, `pageSize` |
| `list_personas` | `pageSize=50` | `page`, `pageSize` |
| `list_skills` | `pageSize=50` | `page`, `pageSize` |
| `list_skill_assignments` | 50 (local cap — the hub returns every assigning agent) | `limit` |
| `list_mcp_servers` | `pageSize=50` | `page`, `pageSize` |
| `list_groups` | 50 (local cap — the hub endpoint has no pagination) | `limit` |
| `get_group_resources` | 50 (local cap over the hub's 200-per-type list) | `limit`, `include_public` |
| `list_plugins` | `pageSize=50` | `page`, `pageSize` |
| `list_users` | `limit=50` (MCP-side window over the hub's unpaginated list) | `page`, `limit` |
| `list_user_tokens` | 50 rows (local cap) | — (revoke what you no longer use) |
| `list_auth_events` | `pageSize=50` | `page`, `pageSize`, `user`, `type`, `from`/`to` |
| `list_invocations` | `limit=50` | `limit` |
| `get_recent_errors` | `limit=50` | `limit` |
| `get_token_usage` | 50 rows (local cap) | Narrow filters (`agent`, `repository`, `since`/`until`) |
| `get_agent_logs` / `query_logs` | `limit=100`, `since=1h` | `limit`, `since` |
| `list_recent_events` | `count=20` (max 100) | `count` |
| `summarize_agent_activity` | 1000 invocation cap | Default 24h window |
| `get_agent_metrics` | Extracted scalar values | `raw=true` for full Prometheus envelopes |
| `query_metrics` | 20 result series | `limit` |
| `get_platform_health` | Compact summary | `full=true` for complete pod detail |

### Truncation hints

When a response is truncated by a default limit, the tool adds metadata
to the response so agents know they can ask for more:

- **`truncated`**: boolean — `true` when the result was capped.
- **`hint`**: string — how to fetch more data (e.g. "pass limit=N" or "pass page=2").
- **`total`** / **`returned`**: numeric — how many items exist vs. how many were returned.

These fields are **additive** — existing response fields are never
renamed or removed. Where the hub already provides pagination metadata
(`total`, `page`, `pageSize`, `totalPages`), those fields are preserved
and `truncated`/`hint` are added alongside them.

### Bare array wrapping

If a hub endpoint returns a bare JSON array (no object wrapper), the
response is wrapped as `{"items": [...], "truncated": ..., "hint": ...}`
to provide a place for the truncation metadata.

## Spec parity: which routes are tools, and which are not

Every operation in [`openapi/hub.yaml`](../openapi/hub.yaml) states its MCP
surface in the spec itself — exactly one of:

```yaml
  /api/v1/users:
    get:
      operationId: listUsers
      x-mcp-tool: list_users          # this route is the typed surface for this tool
    post:
      operationId: createUser
      x-mcp-tool: create_user
```

```yaml
  /api/v1/chat/sessions:
    post:
      operationId: createChatSession
      x-mcp-not-exposed: "chat writes need an attribution + run-trigger decision (see #329)"
```

Two checks make that honest:

- `services/hub/internal/api/openapi_mcp_marker_test.go` fails when an operation
  carries neither marker, both, or an empty one — so a new hub route cannot merge
  as an undocumented gap.
- `services/mcp/internal/mcp/parity_test.go` fails when a marked tool is not
  registered by the MCP server, or a registered tool has no row that names it.

An aggregate tool (`summarize_workflows`, `summarize_agent_activity`, the two log
and the two metrics tools) reads a route another tool already names, so its row
carries a list:

```yaml
      x-mcp-tool:
        - list_agents
        - summarize_workflows
```

A deliberate non-exposure is not a bug to fix silently — the reason string says
why, and which issue picks it up.

## Example conversations

Once your local agent is connected, you can ask it things in plain
language and it will compose the right tool calls:

- *"What workflows do I have running?"* → `summarize_workflows`
- *"Show me the code-reviewer agent's persona."* → `get_agent` + `get_persona`
- *"Which triggers fire on new pull requests?"* → `list_triggers` (or `summarize_workflows`), filtered by the agent
- *"How much did agents cost today, and did anything error?"* → `get_token_usage` + `get_recent_errors`
- *"What did the last invocation of the triager do?"* → `list_invocations` + `get_invocation`
- *"Is the platform healthy?"* → `get_platform_health` + `get_stats`
- *"Update the code-reviewer to use qwen3.5:cloud and lower the temperature to 0.2."* → `update_agent`
- *"The reviewer keeps overflowing the context on my Ollama box — declare 128k."* → `update_agent` (`context_window: 131072`) — the value must match what the endpoint enforces, not the model's paper limit
- *"Rename the developer agent to agent-developer and the forgejo connector to connector-forgejo-ainsel."* → `update_agent` (`display_name`) + `update_connector` (`display_name`) — channels follow the new names automatically
- *"Can the reviewer see the screenshots attached to that issue?"* → `update_agent` (`vision: true`) — the flag is a switch, not a capability readout: nothing probes the endpoint, so the model behind it has to accept images, and the agent picks the flag up when its pod next starts
- *"Add a cron trigger that asks the summarizer to write a daily standup at 9am on weekdays."* → `create_cron_trigger`
- *"Create a new trigger that sends issue comments to the triager."* → `create_trigger`
- *"Edit the reviewer persona to add a rule about not commenting on imports."* → `update_persona`

The read/mutate split matters: reads are cheap and side-effect free, so
encourage the agent to gather context before making changes. Mutation
tools act immediately against the hub (which then reconciles Kubernetes
state) — there is no pending-change staging yet, so review what the
agent proposes before it calls a write tool.

## Local development

```bash
cd services/mcp
make build
# or: go build -o bin/ainsel-mcp ./cmd/server

PORT=8080 \
OIDC_ISSUER=https://oidc.example.com \
OIDC_AUDIENCE=<your-token-audience> \
OIDC_CLIENT_ID=<your-pkce-client-id> \
MCP_RESOURCE_URL=http://localhost:8080 \
HUB_URL=http://localhost:8080 \
INTERNAL_VALIDATE_SECRET=<shared-secret> \
./bin/ainsel-mcp
```

The server only needs `HUB_URL` to reach the hub; everything else
(e.g. Prometheus) is accessed through the hub. Run
`make test` for the test suite.

## Reference

- [`services/mcp/README.md`](../services/mcp/README.md) — service-level README, env vars, build
- [`services/chat-mcp/README.md`](../services/chat-mcp/README.md) — the **chat sidecar** MCP (different scope: gives an _agent pod_ chat tools; this doc is about the **platform** MCP for operators)
- [Hub REST API](api-reference.md) — what the hub-backed tools proxy to
- [Event schema](event-schema.md) — payload shape returned by the event-queue tools
- [Administrator guide](administrator-guide.md) — the "Talking to AInsel via MCP" section
- [Architecture](architecture.md) — where the MCP server sits in the platform
