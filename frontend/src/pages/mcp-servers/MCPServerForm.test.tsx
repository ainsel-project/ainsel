import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { MCPServerForm } from './MCPServerForm'
import { renderWithProviders } from '../../test/renderWithProviders'

// Issue #146: an externally managed MCP server is read-only in the console —
// the hub refuses update/delete with 409, so the form offers neither.
function stubServer(server: Record<string, unknown>) {
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string) => {
      if (url.includes('/mcp-servers/example-mcp')) {
        return Promise.resolve(new Response(JSON.stringify(server), { status: 200 }))
      }
      return Promise.resolve(new Response('{}', { status: 200 }))
    }),
  )
}

function renderForm() {
  return renderWithProviders(
    <Routes>
      <Route path="/settings/mcp-servers/:name" element={<MCPServerForm />} />
    </Routes>,
    { route: '/settings/mcp-servers/example-mcp' },
  )
}

describe('MCPServerForm (externally managed)', () => {
  beforeEach(() => {
    stubServer({
      name: 'example-mcp',
      displayName: 'Example MCP',
      url: 'http://example-mcp',
      managedBy: 'helm',
      createdAt: '2026-05-01T00:00:00Z',
      updatedAt: '2026-05-01T00:00:00Z',
    })
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('hides Save and Delete and marks the server as managed', async () => {
    renderForm()
    await waitFor(() => expect(screen.getByText('managed by helm')).toBeInTheDocument())
    expect(screen.queryByRole('button', { name: /^save$/i })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^delete$/i })).not.toBeInTheDocument()
  })
})

describe('MCPServerForm (console-managed)', () => {
  beforeEach(() => {
    stubServer({
      name: 'example-mcp',
      displayName: 'Example MCP',
      url: 'http://example-mcp',
      managedBy: 'user',
      createdAt: '2026-05-01T00:00:00Z',
      updatedAt: '2026-05-01T00:00:00Z',
    })
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('keeps Save and Delete and shows no badge', async () => {
    renderForm()
    await waitFor(() => expect(screen.getByDisplayValue('http://example-mcp')).toBeInTheDocument())
    expect(screen.queryByText('managed by user')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /^save$/i })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /^delete$/i })).toBeInTheDocument()
  })
})

// Issue #427: a plugin-managed row whose plugin stopped managing it is stuck
// behind the hub's 409. Admins get a force-delete path in the console;
// non-admins keep the read-only treatment.
describe('MCPServerForm (plugin-managed, issue #427)', () => {
  let deletedUrls: string[]
  function stubPluginServer(server: Record<string, unknown>, isAdmin: boolean) {
    deletedUrls = []
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string, init?: RequestInit) => {
        if (url.includes('/plugin-context')) {
          return Promise.resolve(new Response(JSON.stringify({ isAdmin }), { status: 200 }))
        }
        if (url.includes('/mcp-servers/example-mcp')) {
          if (init?.method === 'DELETE') {
            deletedUrls.push(url)
            return Promise.resolve(new Response(null, { status: 204 }))
          }
          return Promise.resolve(new Response(JSON.stringify(server), { status: 200 }))
        }
        return Promise.resolve(new Response('{}', { status: 200 }))
      }),
    )
  }

  const pluginServer = {
    name: 'example-mcp',
    displayName: 'Example MCP',
    url: 'http://example-mcp',
    managedBy: 'plugin-example',
    createdAt: '2026-05-01T00:00:00Z',
    updatedAt: '2026-05-01T00:00:00Z',
  }

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('offers admins a force-delete that confirms with force=true', async () => {
    const user = userEvent.setup()
    stubPluginServer(pluginServer, true)
    renderForm()
    const deleteButton = await waitFor(() =>
      screen.getByRole('button', { name: /^delete$/i }),
    )
    await user.click(deleteButton)
    // The modal is open now: confirm it (the modal's confirm button is the
    // destructive one whose label is still "Delete"; it is the last match
    // because the dialog portals to the end of the document).
    const buttons = await screen.findAllByRole('button', { name: /^delete$/i })
    await user.click(buttons[buttons.length - 1])
    await waitFor(() => expect(deletedUrls.length).toBe(1))
    expect(deletedUrls[0]).toContain('force=true')
  })

  it('hides Delete from non-admins on plugin rows', async () => {
    stubPluginServer(pluginServer, false)
    renderForm()
    await waitFor(() =>
      expect(screen.getByText('managed by plugin-example')).toBeInTheDocument(),
    )
    expect(screen.queryByRole('button', { name: /^delete$/i })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^save$/i })).not.toBeInTheDocument()
  })
})
