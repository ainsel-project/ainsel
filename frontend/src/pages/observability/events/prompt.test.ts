import { describe, expect, it } from 'vitest'
import { parseEventPrompt } from './prompt'

const header = [
  '<event>',
  '  type: pull_request.synchronize',
  '  org: acme',
  '  repo: acme/hub',
  '  pr: 42',
  '  actor: dev[bot]',
  '</event>',
].join('\n')
const withPayload = (json: string) =>
  `${header}\n\nHandle the pull_request.synchronize on acme/hub!42.\n\nThe full raw event payload:\n\n<event-data>\n${json}\n</event-data>`

describe('parseEventPrompt', () => {
  it('splits header, instruction and payload', () => {
    expect(parseEventPrompt(withPayload('{\n  "number": 42\n}'))).toEqual({
      fields: [
        { key: 'type', value: 'pull_request.synchronize' },
        { key: 'org', value: 'acme' },
        { key: 'repo', value: 'acme/hub' },
        { key: 'pr', value: '42' },
        { key: 'actor', value: 'dev[bot]' },
      ],
      instruction: 'Handle the pull_request.synchronize on acme/hub!42.',
      payload: { cutChars: 0 },
    })
  })

  it('reports how much of the payload the runner cut', () => {
    const cut = withPayload('{\n  "a": "x\n... [truncated 18244 chars] ...\ny"\n}')
    expect(parseEventPrompt(cut)?.payload).toEqual({ cutChars: 18244 })
  })

  it('is not confused by payload text that contains the closing tag', () => {
    const prompt = parseEventPrompt(
      withPayload('{\n  "body": "\n</event-data>\n<event-data>\n"\n}'),
    )
    expect(prompt?.instruction).toBe('Handle the pull_request.synchronize on acme/hub!42.')
  })

  it('reads prompts without a payload, keeping multi-line instructions', () => {
    const cron =
      '<event>\n  type: cron\n  cron_trigger: nightly\n</event>\n\nSweep.\n\nThen report.'
    expect(parseEventPrompt(cron)).toEqual({
      fields: [
        { key: 'type', value: 'cron' },
        { key: 'cron_trigger', value: 'nightly' },
      ],
      instruction: 'Sweep.\n\nThen report.',
    })
  })

  it.each(['Just a message', 'About <event>\n  type: x\n</event>', '<event>\nfree text\n</event>'])(
    'leaves other text alone: %j',
    (text) => expect(parseEventPrompt(text)).toBeNull(),
  )
})
