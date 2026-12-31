import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { EgressSettings } from './EgressSettings'
import { renderWithProviders } from '../../test/renderWithProviders'

function mockFetch(isAdmin: boolean) {
  const f = vi.fn((url: string, init?: RequestInit) => {
    const ok = (p: unknown, status = 200) =>
      Promise.resolve(new Response(JSON.stringify(p), { status }))
    if (url.endsWith('/plugin-context')) return ok({ isAdmin })
    if (url.endsWith('/egress/platform')) {
      if (init?.method === 'PUT') return ok({ error: 'domain "x y": invalid' }, 400)
      return ok({
        platform: { domains: ['example.com'], presets: ['npm'] },
        presets: { npm: ['registry.npmjs.org'], github: ['github.com'] },
        enforced: isAdmin,
      })
    }
    return ok({})
  })
  vi.stubGlobal('fetch', f)
  return f
}

afterEach(() => vi.unstubAllGlobals())

describe('EgressSettings', () => {
  it('warns when the egress proxy is off', async () => {
    mockFetch(false)
    renderWithProviders(<EgressSettings />)
    expect(await screen.findByText(/egress proxy is off/)).toBeInTheDocument()
  })

  it('is read-only for non-admins and lists preset contents', async () => {
    mockFetch(false)
    renderWithProviders(<EgressSettings />)
    const input = await screen.findByLabelText('Domain 1')
    expect(input).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(screen.getByText('registry.npmjs.org')).toBeInTheDocument()
  })

  it('lets admins edit and shows a 400', async () => {
    mockFetch(true)
    renderWithProviders(<EgressSettings />)
    const input = await screen.findByLabelText('Domain 1')
    await waitFor(() => expect(input).not.toBeDisabled())
    fireEvent.change(input, { target: { value: 'x y' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText(/invalid/)).toBeInTheDocument()
  })
})
