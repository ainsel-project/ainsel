import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  getAgentEgress,
  getGroupEgress,
  putAgentEgress,
  putGroupEgress,
  putPlatformEgress,
} from './egress'
import { ApiError } from './client'

function stub(status: number, payload: unknown) {
  const f = vi.fn(() => Promise.resolve(new Response(JSON.stringify(payload), { status })))
  vi.stubGlobal('fetch', f)
  return f
}

afterEach(() => vi.unstubAllGlobals())

describe('egress api', () => {
  it('PUTs the platform rule', async () => {
    const f = stub(200, { platform: { domains: ['a.com'], presets: [] }, presets: {} })
    await putPlatformEgress({ domains: ['a.com'], presets: [] })
    const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toMatch(/\/egress\/platform$/)
    expect(init.method).toBe('PUT')
    expect(JSON.parse(String(init.body))).toEqual({ domains: ['a.com'], presets: [] })
  })

  it('encodes group ids and agent names in the path', async () => {
    const f = stub(200, {})
    await getGroupEgress('g 1')
    await putGroupEgress('g 1', { domains: [], presets: ['npm'] })
    await getAgentEgress('a/b')
    await putAgentEgress('a/b', { domains: [], presets: [] })
    const urls = f.mock.calls.map((c) => (c as unknown as [string])[0])
    expect(urls[0]).toMatch(/\/groups\/g%201\/egress$/)
    expect(urls[1]).toMatch(/\/groups\/g%201\/egress$/)
    expect(urls[2]).toMatch(/\/agents\/a%2Fb\/egress$/)
    expect(urls[3]).toMatch(/\/agents\/a%2Fb\/egress$/)
  })

  it('surfaces a 400 message as ApiError', async () => {
    stub(400, { error: 'domain "https://x": write the host name only' })
    await expect(putPlatformEgress({ domains: ['https://x'], presets: [] })).rejects.toSatisfy(
      (e) => e instanceof ApiError && e.status === 400 && /host name only/.test(e.message),
    )
  })
})
