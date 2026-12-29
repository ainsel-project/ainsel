import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { PluginManifest } from '@ainsel/plugin-sdk'
import { PluginPagesNav } from './PluginPagesNav'
import { PluginPinsProvider, pluginPinsStorageKey } from '../../plugins/pluginPins'

const manifest = {
  id: 'memory',
  displayName: 'Memory',
  pluginApi: '1.1',
  ui: {
    entry: '/static/ui/index.js',
    pages: [
      { path: '/', label: 'Memories', section: 'Memory' },
      { path: '/setup', label: 'Setup', section: 'Memory', visibility: 'admin' },
    ],
  },
} as unknown as PluginManifest

const plugin = { id: 'memory', manifest }

const barePlugin = {
  id: 'bare',
  manifest: {
    id: 'bare',
    displayName: 'Bare',
    pluginApi: '1.1',
    ui: { entry: '/static/ui/index.js', pages: [] },
  },
} as unknown as { id: string; manifest: PluginManifest }

function renderNav(path: string, isAdmin: boolean, p = plugin) {
  return render(
    <PluginPinsProvider operator="testuser">
      <MemoryRouter initialEntries={[path]}>
        <PluginPagesNav plugin={p} isAdmin={isAdmin} />
      </MemoryRouter>
    </PluginPinsProvider>,
  )
}

beforeEach(() => localStorage.clear())
afterEach(() => localStorage.clear())

describe('PluginPagesNav', () => {
  it('renders a labelled tablist of link-backed tabs', () => {
    renderNav('/p/memory', true)
    const tablist = screen.getByRole('tablist', { name: 'Plugin sections' })
    const setup = within(tablist).getByRole('tab', { name: /Setup/i })
    // Link-backed: deep-linkable and openable in a new tab.
    expect(setup).toHaveAttribute('href', '/p/memory/setup')
  })

  it('selects the most specific tab, never two', () => {
    renderNav('/p/memory/setup', true)
    const setup = screen.getByRole('tab', { name: /Setup/i })
    const memories = screen.getByRole('tab', { name: /Memories/i })
    // The nested page wins over the root page — never both (the old spine
    // regression, re-established for the workspace tab strip).
    expect(setup).toHaveAttribute('aria-selected', 'true')
    expect(memories).toHaveAttribute('aria-selected', 'false')
  })

  it('keeps the page tab selected on deep links under its path', () => {
    renderNav('/p/memory/setup/42', true)
    expect(screen.getByRole('tab', { name: /Setup/i })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByRole('tab', { name: /Memories/i })).toHaveAttribute('aria-selected', 'false')
  })

  it('selects the root page tab on its own path', () => {
    renderNav('/p/memory', true)
    expect(screen.getByRole('tab', { name: /Memories/i })).toHaveAttribute('aria-selected', 'true')
  })

  it('leads with a Plugin home tab and selects it on the detail page', () => {
    renderNav('/plugins/memory', true)
    const home = screen.getByRole('tab', { name: 'Plugin' })
    expect(home).toHaveAttribute('href', '/plugins/memory')
    expect(home).toHaveAttribute('aria-selected', 'true')
  })

  it('hides the Plugin home tab and admin pages from non-admins', () => {
    renderNav('/p/memory', false)
    expect(screen.getByRole('tab', { name: /Memories/i })).toBeInTheDocument()
    expect(screen.queryByRole('tab', { name: /Setup/i })).not.toBeInTheDocument()
    // /plugins/:id is admin-only — never offer non-admins a dead end.
    expect(screen.queryByRole('tab', { name: 'Plugin' })).not.toBeInTheDocument()
  })

  it('pins and unpins an individual page without nesting a button in its link', async () => {
    renderNav('/p/memory', true)
    const link = screen.getByRole('tab', { name: /Memories/i })
    expect(link.querySelector('button')).toBeNull()

    await userEvent.click(screen.getByRole('button', { name: 'Pin Memories page' }))
    expect(screen.getByRole('button', { name: 'Unpin Memories page' })).toHaveAttribute(
      'aria-pressed',
      'true',
    )
    const stored = JSON.parse(localStorage.getItem(pluginPinsStorageKey('testuser')) ?? '{}')
    expect(stored.pages).toContain('/p/memory')

    await userEvent.click(screen.getByRole('button', { name: 'Unpin Memories page' }))
    expect(screen.getByRole('button', { name: 'Pin Memories page' })).toHaveAttribute(
      'aria-pressed',
      'false',
    )
  })

  it('pins and unpins a whole plugin', async () => {
    renderNav('/dashboard', true)
    await userEvent.click(screen.getByRole('button', { name: 'Pin all Memory pages' }))
    let stored = JSON.parse(localStorage.getItem(pluginPinsStorageKey('testuser')) ?? '{}')
    expect(stored.plugins).toContain('memory')

    await userEvent.click(screen.getByRole('button', { name: 'Unpin all Memory pages' }))
    stored = JSON.parse(localStorage.getItem(pluginPinsStorageKey('testuser')) ?? '{}')
    expect(stored.plugins).not.toContain('memory')
  })

  it('unpins individual pages together with a whole-plugin pin', async () => {
    renderNav('/p/memory', true)
    await userEvent.click(screen.getByRole('button', { name: 'Pin Memories page' }))
    await userEvent.click(screen.getByRole('button', { name: 'Pin Setup page' }))
    await userEvent.click(screen.getByRole('button', { name: 'Pin all Memory pages' }))
    await userEvent.click(screen.getByRole('button', { name: 'Unpin all Memory pages' }))

    const stored = JSON.parse(localStorage.getItem(pluginPinsStorageKey('testuser')) ?? '{}')
    expect(stored.plugins).not.toContain('memory')
    expect(stored.pages).not.toContain('/p/memory')
    expect(stored.pages).not.toContain('/p/memory/setup')
  })

  it('keeps sibling pages pinned when one page is unpinned from a whole-plugin pin', async () => {
    renderNav('/p/memory', true)
    await userEvent.click(screen.getByRole('button', { name: 'Pin all Memory pages' }))
    await userEvent.click(screen.getByRole('button', { name: 'Unpin Memories page' }))

    const stored = JSON.parse(localStorage.getItem(pluginPinsStorageKey('testuser')) ?? '{}')
    expect(stored.plugins).not.toContain('memory')
    expect(stored.pages).not.toContain('/p/memory')
    expect(stored.pages).toContain('/p/memory/setup')
  })

  it('keeps pin state usable when local storage writes fail', async () => {
    const setItem = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('storage unavailable')
    })
    renderNav('/p/memory', true)

    await userEvent.click(screen.getByRole('button', { name: 'Pin Memories page' }))
    expect(screen.getByRole('button', { name: 'Unpin Memories page' })).toHaveAttribute(
      'aria-pressed',
      'true',
    )
    setItem.mockRestore()
  })

  it('offers page and whole-plugin pin controls to non-admins for public pages', () => {
    renderNav('/p/memory', false)
    expect(screen.getByRole('button', { name: 'Pin Memories page' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Pin all Memory pages' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Pin Setup page' })).toBeNull()
  })

  it('renders just the Plugin home tab for a zero-page plugin (admin)', () => {
    renderNav('/plugins/bare', true, barePlugin)
    const tabs = screen.getAllByRole('tab')
    expect(tabs).toHaveLength(1)
    expect(tabs[0]).toHaveTextContent('Plugin')
    expect(tabs[0]).toHaveAttribute('aria-selected', 'true')
  })

  it('renders nothing for a zero-page plugin as a non-admin', () => {
    const { container } = renderNav('/p/bare', false, barePlugin)
    expect(container).toBeEmptyDOMElement()
  })
})
