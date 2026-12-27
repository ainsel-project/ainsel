import { describe, expect, it } from 'vitest'
import type { ConversationMessage, ConversationRole } from '../../../api/conversations'
import { buildTurns, toolLabel, transcriptStats, type ToolStep } from './transcript'

let nextId = 1
function msg(
  role: ConversationRole,
  content: unknown,
  extra: Partial<ConversationMessage> = {},
): ConversationMessage {
  return {
    id: nextId++,
    agentName: 'review-bot',
    createdAt: '2026-06-10T08:31:26Z',
    role,
    content: typeof content === 'string' ? content : JSON.stringify(content),
    ...extra,
  }
}
const text = (t: string) => ({ type: 'text', text: t })
const thinking = (t: string) => ({ type: 'thinking', text: t })
const call = (id: string, name: string, args: unknown = {}) => ({
  type: 'toolCall',
  id,
  name,
  arguments: args,
})
const result = (toolCallId: string, t: string, isError = false) =>
  msg('toolResult', { toolCallId, isError, content: [text(t)] })

function agentTurn(messages: ConversationMessage[]) {
  const turn = buildTurns(messages).find((t) => t.kind === 'agent')
  if (turn?.kind !== 'agent') throw new Error('no agent turn')
  return turn
}

describe('buildTurns', () => {
  it('separates the final reply from the steps before it', () => {
    const turns = buildTurns([
      msg('user', [text('Review this')]),
      msg('assistant', [thinking('hm'), text('Looking'), call('a', 'read')]),
      result('a', 'package main'),
      msg('assistant', [text('Looks good')]),
    ])
    expect(turns).toEqual([
      { kind: 'user', text: 'Review this' },
      {
        kind: 'agent',
        steps: [
          { kind: 'thinking', text: 'hm' },
          { kind: 'text', text: 'Looking' },
          { kind: 'tool', name: 'read', args: {}, result: 'package main', isError: false },
        ],
        reply: 'Looks good',
      },
    ])
  })

  it('pairs parallel calls with their results by id, not by order', () => {
    const { steps } = agentTurn([
      msg('assistant', [call('a', 'read'), call('b', 'grep')]),
      result('b', 'from b', true),
      result('a', 'from a'),
    ])
    expect(steps).toMatchObject([
      { name: 'read', result: 'from a', isError: false },
      { name: 'grep', result: 'from b', isError: true },
    ])
  })

  it('still pairs a result whose JSON was cut by the size cap', () => {
    const { steps } = agentTurn([
      msg('assistant', [call('a', 'read'), call('b', 'grep')]),
      msg('toolResult', '{"toolCallId":"b","isError":true,"content":[{"type":"text","text":"lon'),
    ])
    expect((steps[0] as ToolStep).result).toBeUndefined()
    expect(steps[1]).toMatchObject({ name: 'grep', isError: true })
    expect((steps[1] as ToolStep).result).toContain('lon')
  })

  it('keeps a result that answers no known call', () => {
    const { steps } = agentTurn([result('gone', 'orphan')])
    expect(steps).toEqual([{ kind: 'tool', result: 'orphan', isError: false }])
  })

  it('leaves the reply empty while the agent is still working', () => {
    expect(agentTurn([msg('assistant', [text('On it'), call('a', 'read')])]).reply).toBeNull()
  })

  it('starts a new turn at every prompt', () => {
    const turns = buildTurns([
      msg('user', 'one'),
      msg('assistant', [text('1')]),
      msg('user', 'two'),
      msg('assistant', [text('2')]),
    ])
    expect(turns.map((t) => t.kind)).toEqual(['user', 'agent', 'user', 'agent'])
  })

  it('folds system rows in as summaries and drops empty blocks', () => {
    const { steps } = agentTurn([
      msg('system', [text('Compacted')]),
      msg('assistant', [thinking(''), text('  '), call('a', 'read')]),
    ])
    expect(steps.map((s) => s.kind)).toEqual(['summary', 'tool'])
  })
})

describe('transcriptStats', () => {
  it('counts calls and failures per tool, most used first', () => {
    const messages = [
      msg('assistant', [thinking('x'), call('a', 'grep'), call('b', 'read')], {
        model: 'm1',
        inputTokens: 100,
        outputTokens: 10,
      }),
      result('a', 'ok'),
      result('b', 'nope', true),
      msg('assistant', [call('c', 'read')], { model: 'm1', inputTokens: 200, outputTokens: 20 }),
      result('c', 'ok'),
      result('gone', 'orphans are not calls'),
    ]
    expect(transcriptStats(messages, buildTurns(messages))).toEqual({
      tools: [
        { name: 'read', calls: 2, failed: 1 },
        { name: 'grep', calls: 1, failed: 0 },
      ],
      toolCalls: 3,
      thinkingBlocks: 1,
      models: ['m1'],
      inputTokens: 300,
      outputTokens: 30,
    })
  })
})

describe('toolLabel', () => {
  it('uses the MCP server display name when it is registered', () => {
    const names = new Map([['forge-1', 'Forgejo']])
    expect(toolLabel('mcp__forge-1__get_pull_request', names)).toBe('Forgejo: get pull request')
  })

  it('falls back to a readable identifier', () => {
    expect(toolLabel('mcp__chat__send_reply')).toBe('Chat: send reply')
    expect(toolLabel('read_file')).toBe('Read file')
  })
})
