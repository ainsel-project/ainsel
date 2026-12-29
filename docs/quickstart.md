# Quick Start

AInsel is a Kubernetes-native agent orchestrator: events go in, your AI agents
react — with whatever persona, skills, tools, and MCP servers you give them.
Administrators configure agents (model, persona, tools, triggers) once; end
users keep using their existing tools and benefit from the AI through normal
artifacts — a review comment, an issue label, a draft reply.

This page is a 5-minute orientation. For the full technical reference, see the [Architecture](architecture) doc; for the admin journey with cookbook examples, see the [Administrator Guide](administrator-guide).

## What AInsel does

A connector wraps webhook deliveries (from Forgejo or GitHub, or any
HMAC-signed source) into a pass-through event envelope — no normalization.
The hub matches events against triggers and routes them to agents via the
event queue. In the standard forge setup, agents act on the forge —
commenting, opening PRs, pushing code. Agents, connector gateways, and
runtime images are Kubernetes CRDs managed by a single Helm chart; triggers,
cron triggers, personas, skills, MCP servers, and the channel registry live
in the hub's PostgreSQL database.

## The core building blocks

| Concept | What it is | Where in the UI |
|---|---|---|
| **Agent** | One AI worker: its own persona, model, and runtime, plus per-agent overrides for tools, skills, MCP servers and environment. | **Fleet → Agents** (`/agents`) |
| **Persona** | The versioned prompt that defines an agent's behaviour. Shared templates live in the library; an agent can fork its own private copy. | **Library → Personas** (`/personas`) |
| **Agent Image** | The runtime profile: container image with tools, env vars, skills and MCP servers that agents inherit from. | **Library → Images** (`/agent-images`) |
| **Connector** | Bridge between AInsel and an external system (Forgejo/GitHub webhooks today; any signed webhook source via config). | **Admin → Connectors** (`/connectors`) |
| **Trigger** | Rule that decides when an agent fires (event type + filter). | Agent workspace → **Triggers** (`/agents/:id/triggers`) |
| **Skill** | A reusable capability an agent can invoke (e.g. forgejo, git, shell). | **Library → Skills** (`/skills`) |
| **MCP server** | A registry entry for a remote MCP server agents can connect to. | **Library → MCPs** (`/settings`) |

The sidebar mirrors this: **Fleet** holds the agents you operate, **Library** holds the shared building blocks they draw from, and **Admin** holds users, groups and connectors. **Plugins** has its own section for the plugin roster; use the pin controls in a plugin's workspace to keep frequently used pages or a whole plugin in that section. Anything an agent owns outright is edited in sections inside that agent's workspace (`/agents/:id`), not in the library.

## How to get started

1. **Deploy** — Install the released Helm chart into a Kubernetes namespace:
   `helm upgrade --install ainsel oci://ghcr.io/ainsel-project/charts/ainsel --version <X.Y.Z> -n ainsel --create-namespace -f values.yaml`
   (`<X.Y.Z>` = the chart version from the
   [releases page](https://github.com/ainsel-project/ainsel/releases), no `v`
   prefix; the pull is anonymous). See the [Deployment Guide](deployment).

2. **Connect a source** — Register a connector (e.g. a Forgejo webhook) so events start flowing. See `/connectors` in the UI.

3. **Create a persona** — Write the prompt that defines your agent's behaviour. Personas are versioned — you can roll back. See `/personas`.

   ![The Persona Library: three shared templates — Code reviewer (V7), Issue
   triager (V3) and Docs writer (V2) — listed by name, description, version,
   age and how many agents use them, under a note that personas an agent owns
   privately are edited in that agent's Persona section and do not appear
   here](images/personas.webp)

   *Shared templates live here and carry a version per edit; an agent's own
   forked copy is edited on its Persona section instead.*

4. **Build an agent image** — Define the container image with the tools, environment variables, and MCP servers your agent needs. See `/agent-images`.

   ![The Agent Images page: three runtime profiles — AInsel Reviewer (Pi),
   AInsel Triage (Pi) and AInsel Docs (Pi) — listed by name, image URL and
   tool count](images/agent-images.webp)

   *An image is a runtime profile shared by agents: the URL, the environment, the
   tools and the MCP servers. Edit it once and every agent pointing at it picks
   the change up.*

5. **Create an agent** — **Fleet → Agents → New Agent** walks you through five steps: identity and group, runtime image, model and provider, persona, then a review of what will be created. Each step validates on its own, so nothing is submitted half-filled.

   ![The New Agent wizard on its Model step, with the five-step rail above —
   Identity done, Runtime done, Model current — over fields for model, max
   turns, context window, model licence, provider and provider API key, plus
   the text-only image-input toggle](images/agent-wizard.webp)

   *Step 3 of 5: model and provider. The licence field is where you record the
   licence the model arrives under — the console records it, it never verifies it.*

6. **Tune the agent** — After creation, the agent's workspace holds what belongs to that agent alone, one section each: **Persona** (fork an agent-owned copy of a shared template), **Runtime & env** (switch image, override environment variables), **Tools & MCP** (tool selection and MCP servers) and **Skills**. Overrides start out inherited from the image; the first change pins them to the agent.

7. **Add triggers** — Decide when the agent fires from its **Triggers** section, where event subscriptions and cron schedules share one list (add entries with **New**). The agent's own **Channel** section shows and edits the channel its events arrive on. That agent-owned channel is not listed on the Channels page, and its old `/channels/<id>` link redirects to the agent's Channel section.

8. **Watch it work** — Monitor activity on the dashboard (`/dashboard`), drill into invocations (`/activity`), and check token usage and errors (`/observability`).

## Connect a local agent via MCP

AInsel exposes an MCP server so you can connect a local agent (Claude Code, Cursor, etc.) to inspect and control the platform. See the [MCP guide](mcp) for OAuth discovery URLs and a ready-to-paste config snippet.

## Where to go next

- [Architecture](architecture) — full system architecture and data flow
- [Administrator Guide](administrator-guide) — end-to-end admin journey with cookbook examples
- [CRD Reference](crd-reference) — CRD specifications
- [API Reference](api-reference) — hub REST API