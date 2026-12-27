import { useMemo, type ReactNode } from 'react'
import { Link, useParams } from 'react-router-dom'
import { birthChannelPath } from '../../../api/channels'
import { useConversations } from '../../../api/conversations'
import { useCronTriggers } from '../../../api/cronTriggers'
import { useEvent } from '../../../api/events'
import type { ActivityMatchResult } from '../../../api/events'
import {
  useInvocations,
  invocationStatusVariant,
  effectiveRunState,
  runStateLabel,
  taskRunState,
  taskTimedOut,
  type InvocationEntry,
} from '../../../api/invocations'
import { useMCPServers } from '../../../api/mcpServers'
import { useTriggers } from '../../../api/triggers'
import { EventJourney } from '../../../components/journey/EventJourney'
import { ConnectorLabel } from '../../../components/ConnectorLabel'
import { EntityLink } from '../../../components/EntityLink'
import { agentPath, connectorPath } from '../../../components/entityPaths'
import { useAgents } from '../../../api/agents'
import { useConnectors } from '../../../api/connectors'
import { Titleblock } from '../../../layout/Titleblock'
import { Panel } from '../../../primitives/Panel'
import { ScrollToTop } from '../../../primitives/ScrollToTop'
import { SectionStatus } from '../../../primitives/SectionStatus'
import { Tag } from '../../../primitives/Tag'
import { formatISO } from '../../../utils/time'
import { ConversationTranscript } from './ConversationTranscript'
import { PayloadViewer } from './PayloadViewer'
import { PluginSlot } from '../../../plugins/PluginSlot'
import './EventView.css'

// The event's match result — the same axis the Activity toolbar's Match
// filter narrows.
function MatchTag({ match }: { match: ActivityMatchResult }) {
  if (match === 'matched') return <Tag variant="ok">MATCH</Tag>
  if (match === 'error') return <Tag variant="err">ERR</Tag>
  return <Tag variant="stale">SKIP</Tag>
}

function formatDuration(ms: number | undefined): string {
  return ms !== undefined ? `${(ms / 1000).toFixed(1)}s` : '—'
}

// Poll interval for the event detail page while any invocation is still
// running. Conversation messages are reported incrementally per LLM turn and
// invocation records are completed by the agent's ack — without polling, a
// page opened before the run finished would never show them.
const RUNNING_POLL_MS = 5000

// The hub's cap for one conversations request. It returns the oldest messages
// first, so its default of 100 would cut the final answer off a long run.
const MAX_MESSAGES = 500

/** Trigger id → name. Events record the id of whichever trigger matched, and
 *  both webhook and cron triggers can. */
function useTriggerNames(): ReadonlyMap<string, string> {
  const { data: triggers } = useTriggers({ pageSize: 200 })
  const { data: cronTriggers } = useCronTriggers({ pageSize: 200 })
  return useMemo(
    () =>
      new Map(
        [...(triggers?.items ?? []), ...(cronTriggers?.items ?? [])].map((t) => [t.id, t.name]),
      ),
    [triggers, cronTriggers],
  )
}

/** A display name over the id it stands for; just the id when no name is known
 *  (the entity was deleted, or this caller cannot read it). */
function NamedId({
  name,
  id,
  render = (label) => label,
}: {
  name?: string
  id: string
  render?: (label: string) => ReactNode
}) {
  return (
    <div>
      <b>{render(name || id)}</b>
      {name && name !== id ? <div className="match-id">{id}</div> : null}
    </div>
  )
}

// Explains why a transcript is empty, using the derived run state of the
// backing agent_tasks row (#195, #422). A queued task means the agent has not
// even started — very different from "the agent ran and produced nothing".
// In per-task Job mode the row stays "pending" while the pod works, so the
// derived state (claim or conversation evidence), not task.status, decides.
function transcriptEmptyState(invocation: InvocationEntry): string {
  const t = invocation.task
  if (!t) return 'No conversation recorded for this invocation.'
  const state = taskRunState(t)
  if (state === 'queued') {
    return t.attempts > 0
      ? `Waiting in queue — attempt ${t.attempts} failed, retrying before the agent starts.`
      : 'Waiting in queue — the agent has not started this task yet.'
  }
  if (state === 'running') {
    return `Processing — the agent is working on this task (attempt ${t.attempts + 1}).`
  }
  return 'No conversation recorded for this invocation.'
}

function InvocationDetail({
  invocation,
  triggerNames,
}: {
  invocation: InvocationEntry
  triggerNames: ReadonlyMap<string, string>
}) {
  const { data: agentData } = useAgents({ pageSize: 200 })
  const agentIds = useMemo(() => new Set((agentData?.items ?? []).map((a) => a.id)), [agentData])
  const conversations = useConversations(
    { invocation: invocation.id, limit: MAX_MESSAGES },
    // Keep polling the transcript while the invocation runs so the
    // incrementally reported messages appear without a manual refresh.
    { refetchInterval: invocation.status === 'running' ? RUNNING_POLL_MS : false },
  )
  const messages = useMemo(() => conversations.data?.messages ?? [], [conversations.data])
  const total = conversations.data?.total
  const tokens = useMemo(
    () => messages.reduce((sum, m) => sum + (m.inputTokens ?? 0) + (m.outputTokens ?? 0), 0),
    [messages],
  )

  const { data: servers } = useMCPServers()
  const serverNames = useMemo(
    () =>
      new Map(
        (Array.isArray(servers) ? servers : []).map((s) => [s.name, s.displayName || s.name]),
      ),
    [servers],
  )
  const agentLabel =
    agentData?.items?.find((a) => a.id === invocation.agentId)?.name ??
    invocation.agentName ??
    invocation.agent
  const trigger = invocation.trigger ?? invocation.triggerName

  const runState = effectiveRunState(invocation)
  // Success after an attempt the runner's turn timer killed: same vocabulary,
  // never an unqualified tick (#392).
  const timedOut = taskTimedOut(invocation.task)
  // Compose both suffixes: a retried task that has waited past the start
  // deadline carries the more actionable signal, so never hide "stuck"
  // behind "attempt N" (or vice versa).
  const queuedDetail =
    runState === 'queued' && invocation.task
      ? `${invocation.task.attempts > 0 ? ` · attempt ${invocation.task.attempts}` : ''}${
          invocation.task.stuck ? ' · stuck' : ''
        }`
      : ''

  return (
    <Panel title={`Invocation ${invocation.id} · ${agentLabel}`} className="cropped">
      {/* One compact key/value row, not five full KPI cards — five facts do
          not need five frames (docs/conventions.md, "Console UI
          consistency"). */}
      <div className="info-grid cols-5">
        <div>
          <div className="k">Agent</div>
          <div className="v">
            <EntityLink
              id={invocation.agentId}
              known={agentIds}
              label={agentLabel}
              path={agentPath}
            />
          </div>
        </div>
        <div>
          <div className="k">Trigger</div>
          <div className="v">
            {(trigger && triggerNames.get(trigger)) || invocation.triggerName || trigger || '—'}
          </div>
        </div>
        <div>
          <div className="k">State</div>
          <div className="v">
            {/* The derived run state: a task with no worker yet reads queued
                (never running), a live per-task Job run reads running (never
                queued), and a row with nothing behind it reads unknown. */}
            <Tag
              variant={
                timedOut ? invocationStatusVariant('timeout') : invocationStatusVariant(runState)
              }
            >
              {runStateLabel(runState, timedOut)}
              {queuedDetail}
            </Tag>
          </div>
        </div>
        <div>
          <div className="k">Duration</div>
          <div className="v">{formatDuration(invocation.durationMs)}</div>
        </div>
        <div>
          <div className="k">Tokens</div>
          <div className="v">{tokens > 0 ? tokens : '—'}</div>
        </div>
      </div>
      <div style={{ marginTop: 16 }}>
        {conversations.isLoading ? (
          <SectionStatus state="loading" />
        ) : conversations.error ? (
          <SectionStatus state="error" />
        ) : (
          <ConversationTranscript
            messages={messages}
            total={total}
            emptyState={transcriptEmptyState(invocation)}
            agentLabel={agentLabel}
            serverNames={serverNames}
          />
        )}
      </div>

      <div style={{ marginTop: 16 }}>
        <PluginSlot
          slot="invocation.panel"
          props={{ invocationId: invocation.id, agentName: invocation.agent }}
        />
      </div>
    </Panel>
  )
}

export function EventView() {
  const { id } = useParams<{ id: string }>()
  const { data, isLoading, error } = useEvent(id ?? '')
  // Side lists decide which references are linkable: an id whose entity was
  // deleted (or is not readable by this caller) renders plain text, not a 404.
  const { data: agentData } = useAgents({ pageSize: 200 })
  const { data: connectorData } = useConnectors({ pageSize: 200 })
  const agentIds = useMemo(() => new Set((agentData?.items ?? []).map((a) => a.id)), [agentData])
  const agentNames = useMemo(
    () => new Map((agentData?.items ?? []).map((a) => [a.id, a.name])),
    [agentData],
  )
  const triggerNames = useTriggerNames()
  const connectorIds = useMemo(
    () => new Set((connectorData?.items ?? []).map((c) => c.id)),
    [connectorData],
  )
  // Any invocation still running means the event detail is a live view:
  // poll so status flips, new invocations, and the transcript show up.
  const invocations = useInvocations(
    { event: id, pageSize: 50 },
    {
      refetchInterval: (query) =>
        (query.state.data?.items ?? []).some((inv) => inv.status === 'running')
          ? RUNNING_POLL_MS
          : false,
    },
  )

  return (
    <>
      <Titleblock
        crumbs={
          <>
            Operations / <Link to="/observability">Observability</Link> /{' '}
            <Link to="/observability/events">Events</Link> / <b>Detail</b>
          </>
        }
        title={
          <>
            Event <em>Detail</em>
          </>
        }
      />
      <div className="page" style={{ display: 'grid', gap: 24 }}>
        {isLoading ? (
          <Panel className="cropped">
            <SectionStatus state="loading" />
          </Panel>
        ) : error ? (
          <Panel className="cropped">
            <SectionStatus state="error" />
          </Panel>
        ) : data ? (
          <>
            <div className="kpi-row">
              <div className="kpi">
                <div className="hd">
                  <span className="label">When</span>
                </div>
                <div className="figure" style={{ fontSize: 18 }}>
                  {formatISO(data.timestamp)}
                </div>
              </div>
              <div className="kpi">
                <div className="hd">
                  <span className="label">Connector</span>
                </div>
                <div className="figure" style={{ fontSize: 18 }}>
                  {data.connector ? (
                    <EntityLink
                      id={data.connector}
                      known={connectorIds}
                      label={<ConnectorLabel id={data.connector} />}
                      path={connectorPath}
                    />
                  ) : (
                    '—'
                  )}
                </div>
              </div>
              <div className="kpi">
                <div className="hd">
                  <span className="label">Match</span>
                </div>
                <div className="figure">
                  <MatchTag match={data.match} />
                </div>
              </div>
              <div className="kpi">
                <div className="hd">
                  <span className="label">Event ID</span>
                </div>
                <div className="figure" style={{ fontSize: 14 }}>
                  {data.id}
                </div>
              </div>
            </div>

            {data.matches && data.matches.length > 0 ? (
              <Panel title="Matches" className="cropped">
                {data.matches.map((m, i) => (
                  <div key={i} className="match-row">
                    <NamedId name={triggerNames.get(m.trigger)} id={m.trigger} />
                    <span className="text-muted" aria-hidden="true">
                      →
                    </span>
                    <NamedId
                      name={agentNames.get(m.agentId ?? m.agent)}
                      id={m.agent}
                      render={(label) => (
                        <EntityLink
                          id={m.agentId}
                          known={agentIds}
                          label={label}
                          path={agentPath}
                          className="text-link"
                        />
                      )}
                    />
                  </div>
                ))}
              </Panel>
            ) : null}

            <Panel
              title="Channel journey"
              className="cropped"
              right={(() => {
                const href = birthChannelPath(data)
                return href ? (
                  <Link to={href} className="label">
                    Trace channel →
                  </Link>
                ) : undefined
              })()}
            >
              <EventJourney
                connector={data.connector}
                channelId={data.channelId}
                timestamp={data.timestamp}
                matches={(data.matches ?? []).map((m) => ({
                  ...m,
                  trigger: triggerNames.get(m.trigger) ?? m.trigger,
                }))}
              />
            </Panel>

            {invocations.isLoading ? (
              <Panel className="cropped">
                <SectionStatus state="loading" />
              </Panel>
            ) : invocations.error ? (
              <Panel className="cropped">
                <SectionStatus state="error" />
              </Panel>
            ) : (invocations.data?.items.length ?? 0) === 0 ? (
              <Panel title="Invocations" className="cropped">
                <div className="label" style={{ padding: '4px 0' }}>
                  No invocations recorded for this event.
                </div>
              </Panel>
            ) : (
              <>
                {invocations.data?.items.map((inv) => (
                  <InvocationDetail key={inv.id} invocation={inv} triggerNames={triggerNames} />
                ))}
                {(invocations.data?.total ?? 0) > (invocations.data?.items.length ?? 0) ? (
                  <div className="label" style={{ padding: '6px 2px', color: 'var(--ink-3)' }}>
                    Showing {invocations.data?.items.length} of {invocations.data?.total}{' '}
                    invocations.
                  </div>
                ) : null}
              </>
            )}

            {data.payload != null ? (
              <Panel title="Payload" className="cropped">
                <PayloadViewer key={data.id} payload={data.payload} />
              </Panel>
            ) : null}
          </>
        ) : null}
      </div>
      <ScrollToTop />
    </>
  )
}
