import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { Route, Routes } from 'react-router-dom'
import { AgentWorkspace } from './AgentWorkspace'
import { SectionRoute } from './sectionPages'
import { renderWithProviders } from '../../../test/renderWithProviders'
import { agentTestFetch } from './agentTestFetch'

type Effective = { allowAll: boolean; domains: string[] }

function egressPayload(effective: Effective) {
  return {
    agent: { domains: ['api.github.com'], presets: [] },
    groups: [
      { id: 'g1', name: 'Platform Team', rule: { domains: ['github.com'], presets: ['npm'] } },
    ],
    platform: { domains: [], presets: [] },
    effective,
    enforced: true,
  }
}

function mockFetch(effective: Effective, put?: { status: number; body: unknown }) {
  const f = vi.fn((url: string, init?: RequestInit) => {
    if (/\/agents\/a1\/egress$/.test(url)) {
      if (init?.method === 'PUT' && put) {
        return Promise.resolve(new Response(JSON.stringify(put.body), { status: put.status }))
      }
      return Promise.resolve(
        new Response(JSON.stringify(egressPayload(effective)), { status: 200 }),
      )
    }
    return Promise.resolve(agentTestFetch(url, init))
  })
  vi.stubGlobal('fetch', f)
  return f
}

function renderSection() {
  return renderWithProviders(
    <Routes>
      <Route path="/agents/:id" element={<AgentWorkspace />}>
        <Route path=":section" element={<SectionRoute />} />
      </Route>
    </Routes>,
    { route: '/agents/a1/egress' },
  )
}

afterEach(() => vi.unstubAllGlobals())

describe('EgressSection', () => {
  it('renders inherited lists as disabled rows with links', async () => {
    mockFetch({ allowAll: false, domains: ['github.com'] })
    renderSection()
    const row = await screen.findByLabelText('Group Platform Team domain github.com')
    expect(row).toBeDisabled()
    expect(screen.getByRole('link', { name: 'Edit in Settings' })).toHaveAttribute(
      'href',
      '/settings/egress',
    )
    expect(screen.getByRole('link', { name: 'Edit group Platform Team' })).toHaveAttribute(
      'href',
      '/groups/g1',
    )
    expect(screen.getByText('preset npm')).toBeInTheDocument()
    expect(screen.getByText(/within 30 seconds/)).toBeInTheDocument()
  })

  it('shows the effective result for allow-all, a list and nothing', async () => {
    mockFetch({ allowAll: true, domains: [] })
    const first = renderSection()
    expect(await screen.findByText('Can reach every HTTPS destination')).toBeInTheDocument()
    first.unmount()

    mockFetch({ allowAll: false, domains: [] })
    const second = renderSection()
    expect(
      await screen.findByText('Nothing — every HTTPS destination is blocked'),
    ).toBeInTheDocument()
    second.unmount()

    mockFetch({ allowAll: false, domains: ['github.com', 'npmjs.org'] })
    renderSection()
    expect(await screen.findByText('npmjs.org')).toBeInTheDocument()
  })

  it('sends the edited list on save', async () => {
    const f = mockFetch(
      { allowAll: false, domains: ['api.github.com'] },
      { status: 200, body: egressPayload({ allowAll: false, domains: ['api.github.com'] }) },
    )
    renderSection()
    const input = await screen.findByLabelText('Domain 1')
    fireEvent.change(input, { target: { value: 'api.example.com' } })
    fireEvent.click(screen.getByRole('checkbox', { name: 'Preset pypi' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => {
      const put = f.mock.calls.find(([, init]) => init?.method === 'PUT')
      expect(put).toBeTruthy()
      expect(JSON.parse(String(put?.[1]?.body))).toEqual({
        domains: ['api.example.com'],
        presets: ['pypi'],
      })
    })
  })

  it('shows the API error on a 400', async () => {
    mockFetch(
      { allowAll: false, domains: [] },
      { status: 400, body: { error: 'domain "https://x": write the host name only' } },
    )
    renderSection()
    const input = await screen.findByLabelText('Domain 1')
    fireEvent.change(input, { target: { value: 'https://x' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText(/write the host name only/)).toBeInTheDocument()
  })
})
