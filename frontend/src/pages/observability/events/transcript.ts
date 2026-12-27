import type { ConversationMessage } from '../../../api/conversations'

/**
 * Turns the flat, stored message list of one invocation into what a reader
 * wants to see: prompts, the agent's replies, and — folded between them — the
 * steps that led there. Tool calls and their results are separate rows in
 * storage; here they are one step.
 *
 * Parsing is defensive throughout: a row this module does not understand is
 * shown as text, never dropped.
 */

export type ToolStep = {
  kind: 'tool'
  /** Absent when a result arrived without the call it answers. */
  name?: string
  args?: unknown
  /** Undefined while the call is still running (or its result was lost). */
  result?: string
  isError: boolean
}

export type TextStep = { kind: 'thinking' | 'text' | 'summary' | 'other'; text: string }

export type Step = ToolStep | TextStep

export type Turn =
  { kind: 'user'; text: string } | { kind: 'agent'; steps: Step[]; reply: string | null }

export type ToolUsage = { name: string; calls: number; failed: number }

export type TranscriptStats = {
  tools: ToolUsage[]
  toolCalls: number
  thinkingBlocks: number
  models: string[]
  inputTokens: number
  outputTokens: number
}

type Block = Record<string, unknown>

function parseContent(raw: string): unknown {
  try {
    return JSON.parse(raw)
  } catch {
    return raw
  }
}

function isRecord(value: unknown): value is Block {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

export function blocksToText(value: unknown): string {
  if (typeof value === 'string') return value
  if (Array.isArray(value)) {
    return value
      .map((b) => {
        if (typeof b === 'string') return b
        if (isRecord(b) && 'text' in b) return String(b.text ?? '')
        return JSON.stringify(b)
      })
      .join('\n')
  }
  return JSON.stringify(value, null, 2)
}

// The runner caps oversized rows by cutting the serialized string, which leaves
// invalid JSON. The id and error flag are serialized first, so they survive.
const CUT_RESULT = /^\{"toolCallId":"([^"]*)","isError":(true|false)/

function parseToolResult(raw: string): { id?: string; isError: boolean; text: string } {
  const parsed = parseContent(raw)
  if (isRecord(parsed)) {
    return {
      id: typeof parsed.toolCallId === 'string' ? parsed.toolCallId : undefined,
      isError: parsed.isError === true,
      text: blocksToText(parsed.content ?? parsed),
    }
  }
  const cut = CUT_RESULT.exec(raw)
  if (cut) return { id: cut[1], isError: cut[2] === 'true', text: raw }
  return { isError: false, text: blocksToText(parsed) }
}

export function buildTurns(messages: ConversationMessage[]): Turn[] {
  const turns: Turn[] = []
  let steps: Step[] | null = null
  let pending: { id?: string; step: ToolStep }[] = []

  const currentSteps = (): Step[] => {
    if (!steps) {
      steps = []
      turns.push({ kind: 'agent', steps, reply: null })
    }
    return steps
  }

  for (const message of messages) {
    if (message.role === 'user') {
      turns.push({ kind: 'user', text: blocksToText(parseContent(message.content)) })
      steps = null
      pending = []
      continue
    }

    if (message.role === 'toolResult') {
      const { id, isError, text } = parseToolResult(message.content)
      const index = id === undefined ? 0 : pending.findIndex((p) => p.id === id)
      const call = index >= 0 ? pending.splice(index, 1)[0] : undefined
      if (call) {
        call.step.result = text
        call.step.isError = isError
      } else {
        currentSteps().push({ kind: 'tool', result: text, isError })
      }
      continue
    }

    const content = parseContent(message.content)
    if (message.role === 'system') {
      currentSteps().push({ kind: 'summary', text: blocksToText(content) })
      continue
    }

    const blocks: unknown[] = Array.isArray(content) ? content : [blocksToText(content)]
    for (const block of blocks) {
      if (!isRecord(block)) {
        currentSteps().push({ kind: 'text', text: String(block) })
      } else if (block.type === 'text' || block.type === 'thinking') {
        const text = String(block.text ?? '')
        // Providers emit empty blocks around tool calls; they say nothing.
        if (text.trim() !== '') currentSteps().push({ kind: block.type, text })
      } else if (block.type === 'toolCall') {
        const step: ToolStep = {
          kind: 'tool',
          name: String(block.name ?? 'tool'),
          args: block.arguments ?? {},
          isError: false,
        }
        currentSteps().push(step)
        pending.push({ id: typeof block.id === 'string' ? block.id : undefined, step })
      } else {
        currentSteps().push({ kind: 'other', text: JSON.stringify(block) })
      }
    }
  }

  // Text the agent ended on is its reply; text followed by more work is a step.
  for (const turn of turns) {
    if (turn.kind !== 'agent') continue
    const reply: string[] = []
    while (turn.steps.at(-1)?.kind === 'text') {
      reply.unshift((turn.steps.pop() as TextStep).text)
    }
    turn.reply = reply.length > 0 ? reply.join('\n\n') : null
  }
  return turns
}

export function transcriptStats(messages: ConversationMessage[], turns: Turn[]): TranscriptStats {
  const usage = new Map<string, ToolUsage>()
  let thinkingBlocks = 0
  for (const turn of turns) {
    if (turn.kind !== 'agent') continue
    for (const step of turn.steps) {
      if (step.kind === 'thinking') thinkingBlocks++
      if (step.kind !== 'tool' || step.name === undefined) continue
      const entry = usage.get(step.name) ?? { name: step.name, calls: 0, failed: 0 }
      entry.calls++
      if (step.isError) entry.failed++
      usage.set(step.name, entry)
    }
  }
  const tools = [...usage.values()].sort((a, b) => b.calls - a.calls)
  return {
    tools,
    toolCalls: tools.reduce((sum, t) => sum + t.calls, 0),
    thinkingBlocks,
    models: [...new Set(messages.flatMap((m) => (m.model ? [m.model] : [])))],
    inputTokens: messages.reduce((sum, m) => sum + (m.inputTokens ?? 0), 0),
    outputTokens: messages.reduce((sum, m) => sum + (m.outputTokens ?? 0), 0),
  }
}

function humanize(identifier: string): string {
  const words = identifier.replace(/[_-]+/g, ' ').trim()
  return words.charAt(0).toUpperCase() + words.slice(1)
}

/**
 * `mcp__<server>__<tool>` → "<server display name>: <tool>". Tools carry no
 * display name of their own, so the tool half is the identifier made readable;
 * show the raw name next to it wherever exactness matters.
 */
export function toolLabel(name: string, serverNames?: ReadonlyMap<string, string>): string {
  const mcp = /^mcp__(.+?)__(.+)$/.exec(name)
  if (!mcp) return humanize(name)
  return `${serverNames?.get(mcp[1]) ?? humanize(mcp[1])}: ${mcp[2].replace(/[_-]+/g, ' ')}`
}
