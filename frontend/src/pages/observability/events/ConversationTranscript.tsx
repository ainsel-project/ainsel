import { useMemo, useState, type ReactNode } from 'react'
import type { ConversationMessage } from '../../../api/conversations'
import { Tag } from '../../../primitives/Tag'
import { ToggleGroup } from './ToggleGroup'
import {
  buildTurns,
  toolLabel,
  transcriptStats,
  type Step,
  type ToolStep,
  type TranscriptStats,
} from './transcript'
import './EventView.css'

type Props = {
  messages: ConversationMessage[]
  total?: number
  emptyState?: ReactNode
  agentLabel?: string
  /** MCP server name → display name, for tool labels. */
  serverNames?: ReadonlyMap<string, string>
}

type Detail = 'conversation' | 'steps' | 'everything'

const DETAIL_OPTIONS: { value: Detail; label: string }[] = [
  { value: 'conversation', label: 'Conversation' },
  { value: 'steps', label: 'With steps' },
  { value: 'everything', label: 'Everything' },
]

const KIND_LABELS: Record<Step['kind'], string> = {
  thinking: 'Thinking',
  text: 'Writing',
  tool: 'Tool call',
  summary: 'Summary',
  other: 'Other',
}

function plural(n: number, word: string): string {
  return `${n} ${word}${n === 1 ? '' : 's'}`
}

/**
 * Renders the agent conversation captured for an invocation: prompts and
 * replies up front, the thinking and tool calls between them folded away.
 */
export function ConversationTranscript({
  messages,
  total,
  emptyState,
  agentLabel = 'Assistant',
  serverNames,
}: Props) {
  // `revision` remounts the <details> elements when a control is used, so it
  // also resets the ones a reader opened by hand. A poll that only brings new
  // messages leaves them alone.
  const [view, setView] = useState<{ detail: Detail; tool?: string; revision: number }>({
    detail: 'conversation',
    revision: 0,
  })
  const turns = useMemo(() => buildTurns(messages), [messages])
  const stats = useMemo(() => transcriptStats(messages, turns), [messages, turns])

  if (messages.length === 0) {
    return (
      <div className="label" style={{ padding: '4px 0' }}>
        {emptyState ?? 'No conversation recorded.'}
      </div>
    )
  }

  const show = (detail: Detail, tool?: string) =>
    setView((v) => ({ detail, tool, revision: v.revision + 1 }))
  const truncated = total !== undefined && messages.length < total

  return (
    <div>
      <div className="transcript-toolbar">
        <ToggleGroup
          label="Transcript detail"
          options={DETAIL_OPTIONS}
          value={view.detail}
          onChange={(detail) => show(detail)}
        />
      </div>
      <div className="transcript">
        <div className="transcript-turns">
          {turns.map((turn, i) =>
            turn.kind === 'user' ? (
              <article key={i} className="transcript-user" aria-label="User">
                <div className="transcript-who">User</div>
                <p className="transcript-text">{turn.text}</p>
              </article>
            ) : (
              <article key={i} className="transcript-agent" aria-label={agentLabel}>
                {turn.steps.length > 0 ? (
                  <Steps
                    key={view.revision}
                    steps={turn.steps}
                    detail={view.detail}
                    tool={view.tool}
                    serverNames={serverNames}
                  />
                ) : null}
                {turn.reply !== null ? (
                  <div className="transcript-reply">
                    <div className="transcript-who">{agentLabel}</div>
                    <p className="transcript-text">{turn.reply}</p>
                  </div>
                ) : null}
              </article>
            ),
          )}
          {truncated ? (
            <div className="label" style={{ color: 'var(--ink-3)' }}>
              Showing {messages.length} of {total} messages.
            </div>
          ) : null}
        </div>
        <Stats
          stats={stats}
          tool={view.tool}
          serverNames={serverNames}
          onSelectTool={(tool) => show('steps', tool === view.tool ? undefined : tool)}
        />
      </div>
    </div>
  )
}

function Steps({
  steps,
  detail,
  tool,
  serverNames,
}: {
  steps: Step[]
  detail: Detail
  tool?: string
  serverNames?: ReadonlyMap<string, string>
}) {
  const calls = steps.filter((s) => s.kind === 'tool' && s.name !== undefined).length
  const failed = steps.filter((s) => s.kind === 'tool' && s.isError).length
  const visible = tool ? steps.filter((s) => s.kind === 'tool' && s.name === tool) : steps
  if (visible.length === 0) return null
  return (
    <details className="transcript-steps" open={detail !== 'conversation'}>
      <summary>
        <b>{plural(steps.length, 'step')}</b>
        <span className="text-muted">
          {plural(calls, 'tool call')}
          {failed > 0 ? `, ${failed} failed` : ''}
        </span>
        <span className="transcript-strip" aria-hidden="true">
          {steps.map((s, i) => (
            <i key={i} className={s.kind === 'tool' && s.isError ? 'failed' : s.kind} />
          ))}
        </span>
      </summary>
      {visible.map((step, i) => (
        <details key={i} className={`transcript-step ${step.kind}`} open={detail === 'everything'}>
          {step.kind === 'tool' ? (
            <ToolStepBody step={step} serverNames={serverNames} />
          ) : (
            <>
              <summary>
                <span className="transcript-kind">{KIND_LABELS[step.kind]}</span>
                <span className="transcript-preview">{step.text.slice(0, 200)}</span>
              </summary>
              <p className="transcript-text transcript-step-body">{step.text}</p>
            </>
          )}
        </details>
      ))}
    </details>
  )
}

/** The scalar arguments, which are the ones that identify a call at a glance. */
function argsPreview(args: unknown): string {
  if (typeof args !== 'object' || args === null) return ''
  return Object.values(args)
    .filter((v) => v !== null && typeof v !== 'object')
    .map(String)
    .join(' · ')
    .slice(0, 200)
}

function ToolStepBody({
  step,
  serverNames,
}: {
  step: ToolStep
  serverNames?: ReadonlyMap<string, string>
}) {
  return (
    <>
      <summary>
        <span className="transcript-kind">{KIND_LABELS.tool}</span>
        <span className="transcript-preview">
          {step.name !== undefined ? toolLabel(step.name, serverNames) : 'Result without a call'}{' '}
          <span className="transcript-args">{argsPreview(step.args)}</span>
        </span>
        {step.isError ? <Tag variant="err">FAILED</Tag> : null}
      </summary>
      <div className="transcript-step-body">
        {step.name !== undefined ? (
          <>
            <code className="text-muted">{step.name}</code>
            <span className="label">Input</span>
            <pre className="code">
              <code>{JSON.stringify(step.args, null, 2)}</code>
            </pre>
          </>
        ) : null}
        <span className="label">Result</span>
        {step.result !== undefined ? (
          <pre className="code">
            <code>{step.result}</code>
          </pre>
        ) : (
          <span className="text-muted">No result recorded.</span>
        )}
      </div>
    </>
  )
}

function Stats({
  stats,
  tool,
  serverNames,
  onSelectTool,
}: {
  stats: TranscriptStats
  tool?: string
  serverNames?: ReadonlyMap<string, string>
  onSelectTool: (name: string) => void
}) {
  const most = stats.tools[0]?.calls ?? 1
  return (
    <aside className="transcript-stats" aria-label="Run statistics">
      {stats.tools.length > 0 ? (
        <>
          <div className="label">Tool usage</div>
          {stats.tools.map((t) => (
            <button
              key={t.name}
              type="button"
              className="transcript-tool"
              title={t.name}
              aria-pressed={t.name === tool}
              onClick={() => onSelectTool(t.name)}
            >
              <span>
                {toolLabel(t.name, serverNames)}
                {t.failed > 0 ? <small> {t.failed} failed</small> : null}
              </span>
              <b className="num">{t.calls}</b>
              <i aria-hidden="true" style={{ width: `${(t.calls / most) * 100}%` }} />
            </button>
          ))}
        </>
      ) : null}
      <dl>
        <dt>Tool calls</dt>
        <dd className="num">{stats.toolCalls}</dd>
        <dt>Thinking blocks</dt>
        <dd className="num">{stats.thinkingBlocks}</dd>
        <dt>Input tokens</dt>
        <dd className="num">{stats.inputTokens.toLocaleString('en-US')}</dd>
        <dt>Output tokens</dt>
        <dd className="num">{stats.outputTokens.toLocaleString('en-US')}</dd>
        {stats.models.length > 0 ? (
          <>
            <dt>Model</dt>
            <dd>{stats.models.join(', ')}</dd>
          </>
        ) : null}
      </dl>
    </aside>
  )
}
