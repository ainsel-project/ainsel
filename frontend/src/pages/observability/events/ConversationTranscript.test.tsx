import { describe, expect, it } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { ConversationTranscript } from './ConversationTranscript'
import type { ConversationMessage } from '../../../api/conversations'

function msg(
  partial: Partial<ConversationMessage> & Pick<ConversationMessage, 'id' | 'role' | 'content'>,
): ConversationMessage {
  return {
    agentName: 'review-bot',
    createdAt: '2026-06-10T08:31:26Z',
    ...partial,
  }
}

describe('ConversationTranscript', () => {
  it('renders the empty state when there are no messages', () => {
    render(<ConversationTranscript messages={[]} />)
    expect(screen.getByText('No conversation recorded.')).toBeInTheDocument()
  })

  it('renders a user text message', () => {
    render(
      <ConversationTranscript
        messages={[
          msg({
            id: 1,
            role: 'user',
            content: '[{"type":"text","text":"Handle the event"}]',
          }),
        ]}
      />,
    )
    expect(screen.getByText('User')).toBeInTheDocument()
    expect(screen.getByText('Handle the event')).toBeInTheDocument()
  })

  const run = [
    msg({ id: 1, role: 'user', content: '[{"type":"text","text":"Handle the event"}]' }),
    msg({
      id: 2,
      role: 'assistant',
      content: JSON.stringify([
        { type: 'thinking', text: 'Let me inspect the diff' },
        { type: 'toolCall', id: 'c1', name: 'mcp__forge__get_diff', arguments: { path: 'a.go' } },
        { type: 'toolCall', id: 'c2', name: 'bash', arguments: { command: 'make' } },
      ]),
      model: 'claude-x',
      inputTokens: 1100,
      outputTokens: 50,
    }),
    msg({
      id: 3,
      role: 'toolResult',
      content: '{"toolCallId":"c1","isError":false,"content":[{"type":"text","text":"+ line"}]}',
    }),
    msg({
      id: 4,
      role: 'toolResult',
      content: '{"toolCallId":"c2","isError":true,"content":[{"type":"text","text":"denied"}]}',
    }),
    msg({ id: 5, role: 'assistant', content: '[{"type":"text","text":"Done reviewing"}]' }),
  ]
  const thinkingStep = () => screen.getByText('Thinking').closest('details')
  const stepsGroup = () => screen.getByText('3 steps').closest('details')

  it('shows the prompt and the reply, with the steps folded away', () => {
    render(<ConversationTranscript messages={run} agentLabel="Review Bot" />)
    expect(screen.getByText('Handle the event')).toBeVisible()
    expect(screen.getByText('Done reviewing')).toBeVisible()
    expect(screen.getByText('Review Bot')).toBeInTheDocument()
    expect(screen.getByText('2 tool calls, 1 failed')).toBeInTheDocument()
    expect(stepsGroup()).not.toHaveAttribute('open')
  })

  it('shows an event prompt as fields, with the exact text folded away', () => {
    const text =
      '<event>\n  type: issues.opened\n  org: acme\n  repo: acme/hub\n  issue: 7\n  event_id: evt_1\n</event>\n\n' +
      'Handle the issues.opened on acme/hub#7.\n\nThe full raw event payload:\n\n' +
      '<event-data>\n{\n... [truncated 18244 chars] ...\n}\n</event-data>'
    render(
      <ConversationTranscript
        messages={[msg({ id: 1, role: 'user', content: JSON.stringify([{ type: 'text', text }]) })]}
      />,
    )
    expect(screen.getByText('issues.opened')).toBeVisible()
    expect(screen.getByText('#7')).toBeVisible()
    expect(screen.getByText('Handle the issues.opened on acme/hub#7.')).toBeVisible()
    expect(screen.getByText(/18,244 characters cut/)).toBeVisible()
    expect(screen.queryByText('evt_1')).toBeNull()
    expect(screen.getByText(/<event-data>/)).not.toBeVisible()
    fireEvent.click(screen.getByText('Exact prompt'))
    expect(screen.getByText('Exact prompt').closest('details')).toHaveAttribute('open')
  })

  it('opens the steps but keeps thinking collapsed, then opens everything', () => {
    render(<ConversationTranscript messages={run} />)
    fireEvent.click(screen.getByRole('button', { name: 'With steps' }))
    expect(stepsGroup()).toHaveAttribute('open')
    expect(thinkingStep()).not.toHaveAttribute('open')
    fireEvent.click(screen.getByRole('button', { name: 'Everything' }))
    expect(thinkingStep()).toHaveAttribute('open')
    expect(screen.getByText('denied')).toBeVisible()
  })

  it('keeps a hand-opened step open when a poll brings new messages', () => {
    const { rerender } = render(<ConversationTranscript messages={run.slice(0, 4)} />)
    stepsGroup()!.open = true
    rerender(<ConversationTranscript messages={run} />)
    expect(stepsGroup()).toHaveAttribute('open')
  })

  it('counts tool usage and narrows the steps to a selected tool', () => {
    render(<ConversationTranscript messages={run} serverNames={new Map([['forge', 'Forgejo']])} />)
    const forge = screen.getByRole('button', { name: /Forgejo: get diff/ })
    expect(forge).toHaveTextContent('1')
    expect(screen.getByText('1,100')).toBeInTheDocument()
    expect(screen.getByText('claude-x')).toBeInTheDocument()

    fireEvent.click(forge)
    expect(forge).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByText('+ line')).toBeInTheDocument()
    expect(screen.queryByText('denied')).toBeNull()

    fireEvent.click(forge)
    expect(screen.getByText('denied')).toBeInTheDocument()
  })

  it('says when only part of the transcript is shown', () => {
    render(<ConversationTranscript messages={run} total={900} />)
    expect(screen.getByText('Showing 5 of 900 messages.')).toBeInTheDocument()
  })

  it('shows blocks it does not know as JSON', () => {
    render(
      <ConversationTranscript
        messages={[
          msg({ id: 6, role: 'assistant', content: '[{"type":"image","url":"https://x/y.png"}]' }),
        ]}
      />,
    )
    expect(screen.getAllByText(/"url":"https:\/\/x\/y\.png"/).length).toBeGreaterThan(0)
  })

  it('falls back to the raw string when content is not valid JSON', () => {
    render(
      <ConversationTranscript
        messages={[msg({ id: 6, role: 'user', content: 'plain unserialized prompt' })]}
      />,
    )
    expect(screen.getByText('plain unserialized prompt')).toBeInTheDocument()
  })
})
