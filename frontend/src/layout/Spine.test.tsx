import { render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, vi } from 'vitest'
import type { PluginListItem } from '../api/plugins'
import { PluginPinsProvider, pluginPinsStorageKey } from '../plugins/pluginPins'
import { Spine } from './Spine'

function emptyAgentsResponse() {
  return new Response(
    JSON.stringify({ items: [], total: 0, page: 1, pageSize: 200, totalPages: 0 }),
    { status: 200 },
  )
}

let pluginItems: PluginListItem[] = []
let isAdmin = false

function memoryPlugin(overrides: Partial<PluginListItem> = {}): PluginListItem {
  return {
    id: 'memory',
    displayName: 'Memory',
    ready: true,
    manifest: {
      id: 'memory',
      displayName: 'Memory',
      version: '1.0.0',
      pluginApi: '1.1',
      ui: {
        entry: '/static/ui/index.js',
        pages: [
          { path: '/', label: 'Memories', section: 'Memory', icon: 'docs' },
          {
            path: '/setup',
            label: 'Setup',
            section: 'Memory',
            visibility: 'admin',
            icon: 'unknown-glyph',
          },
        ],
      },
    },
    ...overrides,
  }
}

function seedStars(operator: string, stored: { plugins?: string[]; pages?: string[] }) {
  localStorage.setItem(pluginPinsStorageKey(operator), JSON.stringify(stored))
}

function pluginsSection() {
  return screen.getByText('Plugins', { selector: '.nav-section .label' }).closest('div')
    ?.parentElement as HTMLElement
}

function renderAt(path: string, opts: { rail?: boolean; open?: boolean; operator?: string } = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0, staleTime: 0 } },
  })
  const result = render(
    <QueryClientProvider client={queryClient}>
      <PluginPinsProvider operator={opts.operator ?? 'kim'}>
        <MemoryRouter initialEntries={[path]}>
          <Spine
            operator={opts.operator ?? 'kim'}
            rail={opts.rail}
            open={opts.open}
            onClose={opts.open ? () => {} : undefined}
          />
        </MemoryRouter>
      </PluginPinsProvider>
    </QueryClientProvider>,
  )
  return { ...result, queryClient }
}

async function pluginsLoaded(queryClient: QueryClient) {
  await waitFor(() => expect(queryClient.getQueryData(['plugins'])).toEqual(pluginItems))
}

beforeEach(() => {
  pluginItems = []
  isAdmin = false
  localStorage.clear()
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string) => {
      if (url.includes('/plugins')) {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              items: pluginItems,
              total: pluginItems.length,
              page: 1,
              pageSize: 200,
              totalPages: 1,
            }),
            { status: 200 },
          ),
        )
      }
      if (url.includes('plugin-context')) {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              isAdmin,
              sub: 'user-1',
              username: 'testuser',
              groups: [],
            }),
            { status: 200 },
          ),
        )
      }
      return Promise.resolve(emptyAgentsResponse())
    }),
  )
})
afterEach(() => {
  localStorage.clear()
  vi.unstubAllGlobals()
})

describe('Spine', () => {
  it('renders the brand mark and the operator footer', () => {
    renderAt('/dashboard')
    expect(screen.getByText('AInsel')).toBeInTheDocument()
    expect(screen.getByText('kim')).toBeInTheDocument()
  })

  it('marks the route matching the current path as active', () => {
    renderAt('/agents')
    const agents = screen.getByRole('link', { name: /Agents/i })
    expect(agents).toHaveAttribute('aria-current', 'page')
  })

  it('marks the Docs entry as active when on /docs', () => {
    renderAt('/docs')
    const docs = screen.getByRole('link', { name: /Docs/i })
    expect(docs).toHaveAttribute('aria-current', 'page')
  })

  it('marks the Docs entry as active when on /docs/mcp', () => {
    renderAt('/docs/mcp')
    const docs = screen.getByRole('link', { name: /Docs/i })
    expect(docs).toHaveAttribute('aria-current', 'page')
  })

  it('renders all nav items', () => {
    renderAt('/dashboard')
    const expected = [
      'Dashboard',
      'Channels',
      'Activity',
      'Observability',
      'Agents',
      'Images',
      'Personas',
      'Connectors',
      'Docs',
      'MCP Servers',
      'Skills',
    ]
    for (const name of expected) {
      expect(screen.getByRole('link', { name: new RegExp(name, 'i') })).toBeInTheDocument()
    }
  })

  it('has no Chat item: chat lives inside each agent', () => {
    renderAt('/dashboard')
    expect(screen.getByRole('link', { name: /Dashboard/i })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Chat/i })).toBeNull()
  })

  it('groups the shared catalogs under Library', () => {
    renderAt('/dashboard')

    const section = screen.getByText('Library').closest('div')?.parentElement
    expect(section).not.toBeNull()
    for (const name of ['Images', 'Personas', 'Skills', 'MCP Servers']) {
      expect(
        within(section as HTMLElement).getByRole('link', { name: new RegExp(name, 'i') }),
      ).toBeInTheDocument()
    }

    expect(screen.queryByText('Setup')).not.toBeInTheDocument()
  })

  it('links the library entries to their catalog routes', () => {
    renderAt('/dashboard')
    expect(screen.getByRole('link', { name: /Images/i })).toHaveAttribute('href', '/agent-images')
    expect(screen.getByRole('link', { name: /Personas/i })).toHaveAttribute('href', '/personas')
  })

  it('does not render Error Log in nav (redirected to /observability/errors)', () => {
    renderAt('/dashboard')
    expect(screen.queryByRole('link', { name: /Error Log/i })).toBeNull()
  })

  it('no longer renders the Triggers entry (moved under Agent Detail)', () => {
    renderAt('/dashboard')
    expect(screen.queryByRole('link', { name: /^Triggers$/i })).toBeNull()
  })

  it('renders exactly one Plugins overview entry, pointing at the plugins workspace', () => {
    renderAt('/dashboard')
    const links = screen.getAllByRole('link', { name: /Plugins/i })
    expect(links).toHaveLength(1)
    expect(links[0]).toHaveAttribute('href', '/plugins')
  })

  it('puts Plugins in its own section immediately after Operations', () => {
    renderAt('/dashboard')
    const labels = Array.from(
      document.querySelectorAll('.nav > div > .nav-section .label'),
      (element) => element.textContent,
    )
    expect(labels).toEqual(['Operations', 'Plugins', 'Fleet', 'Library', 'Docs', 'Admin'])

    const operations = screen.getByText('Operations').closest('div')?.parentElement
    const plugins = screen
      .getByText('Plugins', { selector: '.nav-section .label' })
      .closest('div')?.parentElement
    expect(within(operations as HTMLElement).queryByRole('link', { name: 'Plugins' })).toBeNull()
    expect(within(plugins as HTMLElement).getByRole('link', { name: 'Plugins' })).toHaveAttribute(
      'href',
      '/plugins',
    )
  })

  // Without stars, plugins stay in the workspace rather than cluttering the
  // main spine.
  it('renders no plugin entries in the spine without stars', () => {
    pluginItems = [memoryPlugin()]
    const { queryClient } = renderAt('/dashboard')
    return pluginsLoaded(queryClient).then(() => {
      expect(screen.queryByRole('link', { name: /Memor/i })).toBeNull()
      expect(screen.queryByRole('link', { name: /Setup/i })).toBeNull()
    })
  })

  it('renders a starred plugin once, by name, linking to its first page', async () => {
    pluginItems = [memoryPlugin()]
    isAdmin = true
    seedStars('kim', { plugins: ['memory'] })
    const { queryClient } = renderAt('/dashboard')
    await pluginsLoaded(queryClient)

    const entry = await within(pluginsSection()).findByRole('link', { name: 'Memory' })
    expect(entry).toHaveAttribute('href', '/p/memory')
    expect(entry).toHaveClass('dynamic')
    expect(entry.querySelector('svg.nav-icon')).not.toBeNull()
    expect(entry.querySelector('.idx')).toHaveTextContent('')
    // One entry for the plugin, never one per page.
    expect(within(pluginsSection()).getAllByRole('link')).toHaveLength(2)
    expect(screen.queryByRole('link', { name: 'Setup' })).toBeNull()
    expect(screen.queryByRole('link', { name: 'Memories' })).toBeNull()
  })

  it('keeps the starred plugin active on every one of its pages', async () => {
    pluginItems = [memoryPlugin()]
    isAdmin = true
    seedStars('kim', { plugins: ['memory'] })
    const { queryClient } = renderAt('/p/memory/setup/42')
    await pluginsLoaded(queryClient)

    expect(await screen.findByRole('link', { name: 'Memory' })).toHaveAttribute(
      'aria-current',
      'page',
    )
    expect(screen.getByRole('link', { name: 'Plugins' })).not.toHaveAttribute(
      'aria-current',
      'page',
    )
  })

  it('links a non-admin to the first page they may see', async () => {
    pluginItems = [
      memoryPlugin({
        manifest: {
          ...memoryPlugin().manifest!,
          ui: {
            entry: '/static/ui/index.js',
            pages: [
              { path: '/setup', label: 'Setup', visibility: 'admin' },
              { path: '/memories', label: 'Memories', icon: 'docs' },
            ],
          },
        },
      }),
    ]
    seedStars('kim', { plugins: ['memory'] })
    const { queryClient } = renderAt('/dashboard')
    await pluginsLoaded(queryClient)

    expect(await screen.findByRole('link', { name: 'Memory' })).toHaveAttribute(
      'href',
      '/p/memory/memories',
    )
  })

  it('shows nothing for a starred plugin with no page the caller may see', async () => {
    pluginItems = [
      memoryPlugin({
        manifest: {
          ...memoryPlugin().manifest!,
          ui: {
            entry: '/static/ui/index.js',
            pages: [{ path: '/setup', label: 'Setup', visibility: 'admin' }],
          },
        },
      }),
    ]
    seedStars('kim', { plugins: ['memory'] })
    const { queryClient } = renderAt('/dashboard')
    await pluginsLoaded(queryClient)
    expect(screen.queryByRole('link', { name: 'Memory' })).toBeNull()
  })

  it.each([
    ['not Ready', { ready: false }],
    ['disabled', { disabled: true }],
  ])('drops a starred plugin when it is %s', async (_label, overrides) => {
    pluginItems = [memoryPlugin(overrides)]
    seedStars('kim', { plugins: ['memory'] })
    const { queryClient } = renderAt('/dashboard')
    await pluginsLoaded(queryClient)
    expect(screen.queryByRole('link', { name: 'Memory' })).toBeNull()
  })

  it('drops a star for an uninstalled plugin without a dead link', async () => {
    seedStars('kim', { plugins: ['memory'] })
    const { queryClient } = renderAt('/dashboard')
    await pluginsLoaded(queryClient)
    expect(screen.queryByRole('link', { name: 'Memory' })).toBeNull()
  })

  it('turns a page star from the earlier per-page stars into a star for its plugin', async () => {
    pluginItems = [memoryPlugin()]
    isAdmin = true
    seedStars('kim', { pages: ['/p/memory/setup'], plugins: [] })
    const { queryClient } = renderAt('/dashboard')
    await pluginsLoaded(queryClient)

    expect(await screen.findByRole('link', { name: 'Memory' })).toHaveAttribute('href', '/p/memory')
    expect(within(pluginsSection()).getAllByRole('link')).toHaveLength(2)
  })

  it('keeps stars isolated by operator', async () => {
    pluginItems = [memoryPlugin()]
    seedStars('other', { plugins: ['memory'] })
    const { queryClient } = renderAt('/dashboard', { operator: 'kim' })
    await pluginsLoaded(queryClient)
    expect(screen.queryByRole('link', { name: 'Memory' })).toBeNull()
  })

  it('ignores malformed star preferences', async () => {
    pluginItems = [memoryPlugin()]
    localStorage.setItem(pluginPinsStorageKey('kim'), '{not json')
    const { queryClient } = renderAt('/dashboard')
    await pluginsLoaded(queryClient)
    expect(screen.queryByRole('link', { name: 'Memory' })).toBeNull()
  })

  it('uses the Plugins glyph when the first page has an unknown icon', async () => {
    pluginItems = [
      memoryPlugin({
        manifest: {
          ...memoryPlugin().manifest!,
          ui: {
            entry: '/static/ui/index.js',
            pages: [{ path: '/', label: 'Memories', icon: 'unknown-glyph' }],
          },
        },
      }),
    ]
    seedStars('kim', { plugins: ['memory'] })
    const { queryClient } = renderAt('/dashboard')
    await pluginsLoaded(queryClient)

    const entry = await screen.findByRole('link', { name: 'Memory' })
    const overview = screen.getByRole('link', { name: 'Plugins' })
    expect(entry.querySelector('svg')?.innerHTML).toBe(overview.querySelector('svg')?.innerHTML)
  })

  it('keeps the Agents entry highlighted on agent detail paths', () => {
    renderAt('/agents/a-1')

    const agents = screen.getByRole('link', { name: 'Agents' })
    expect(agents).toHaveAttribute('aria-current', 'page')
    expect(agents).toHaveClass('active')
  })

  it('numbers the static entries sequentially and marks the numbers decorative', () => {
    renderAt('/dashboard')
    const numbers = Array.from(document.querySelectorAll('.nav-link .idx'))
    expect(numbers.map((el) => el.textContent)).toEqual([
      '01',
      '02',
      '03',
      '04',
      '05',
      '06',
      '07',
      '08',
      '09',
      '10',
      '11',
      '12',
      '13',
      '14',
      '15',
      '16',
    ])
    for (const el of numbers) {
      expect(el).toHaveAttribute('aria-hidden', 'true')
    }
  })

  it('gives every nav entry an icon', () => {
    renderAt('/dashboard')
    const links = Array.from(document.querySelectorAll('.nav-link'))
    expect(links).toHaveLength(16)
    for (const link of links) {
      const icon = link.querySelector('svg.nav-icon')
      expect(icon).not.toBeNull()
      expect(icon).toHaveAttribute('aria-hidden', 'true')
    }
  })

  it('keeps the number out of the accessible name', () => {
    renderAt('/dashboard')
    expect(screen.getByRole('link', { name: /^Dashboard$/ })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /^Users$/ })).toBeInTheDocument()
  })

  describe('rail mode', () => {
    it('shows the icon and exposes the name as title and aria-label', () => {
      renderAt('/dashboard', { rail: true })
      const agents = screen.getByRole('link', { name: 'Agents' })
      expect(agents).toHaveAttribute('aria-label', 'Agents')
      expect(agents).toHaveAttribute('title', 'Agents')
      expect(agents).toHaveClass('nav-link')
      const icon = agents.querySelector('svg.nav-icon')
      expect(icon).not.toBeNull()
      expect(icon).toHaveAttribute('aria-hidden', 'true')
      expect(agents.querySelector('.name')).toBeNull()
    })

    it('shows a starred plugin as an icon with an accessible name and no number', async () => {
      pluginItems = [memoryPlugin()]
      seedStars('kim', { plugins: ['memory'] })
      const { queryClient } = renderAt('/p/memory', { rail: true })
      await pluginsLoaded(queryClient)

      const memory = await screen.findByRole('link', { name: 'Memory' })
      expect(memory).toHaveAttribute('aria-label', 'Memory')
      expect(memory).toHaveAttribute('title', 'Memory')
      expect(memory.querySelector('svg.nav-icon')).not.toBeNull()
      expect(memory.querySelector('.name')).toBeNull()
      expect(memory.querySelector('.idx')).toHaveTextContent('')
    })

    it('hides section labels', () => {
      renderAt('/dashboard', { rail: true })
      for (const label of ['Operations', 'Plugins', 'Fleet', 'Library', 'Docs', 'Admin']) {
        expect(screen.queryByText(label)).toBeNull()
      }
    })

    it('keeps the full menu while the mobile drawer is open', () => {
      renderAt('/agents', { rail: true, open: true })
      const spine = document.querySelector('.spine')
      expect(spine).toHaveClass('open')
      expect(spine).not.toHaveClass('rail')
      expect(screen.getByText('Operations')).toBeInTheDocument()
      expect(screen.getByRole('link', { name: /Dashboard/i })).toBeInTheDocument()
    })
  })
})
