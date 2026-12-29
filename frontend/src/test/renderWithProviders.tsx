import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, type RenderOptions } from '@testing-library/react'
import { MemoryRouter, type MemoryRouterProps } from 'react-router-dom'
import { PluginPinsProvider } from '../plugins/pluginPins'
import type { ReactElement, ReactNode } from 'react'

type Opts = {
  route?: string
  routerProps?: Omit<MemoryRouterProps, 'initialEntries' | 'children'>
  queryClient?: QueryClient
  renderOptions?: RenderOptions
}

export function renderWithProviders(ui: ReactElement, opts: Opts = {}) {
  const queryClient =
    opts.queryClient ??
    new QueryClient({
      defaultOptions: {
        queries: { retry: false, gcTime: 0, staleTime: 0 },
      },
    })

  // The providers go in as RTL's `wrapper`, not around `ui`: `rerender` then
  // re-renders only `ui` inside the same provider instances. A test that
  // rebuilt the tree by hand would have to repeat every provider exactly, and
  // a missing one changes the root element type, which remounts the
  // component under test and silently resets its state.
  const Outer = opts.renderOptions?.wrapper
  function Providers({ children }: { children: ReactNode }) {
    const tree = (
      <PluginPinsProvider operator="testuser">
        <QueryClientProvider client={queryClient}>
          <MemoryRouter initialEntries={[opts.route ?? '/']} {...opts.routerProps}>
            {children}
          </MemoryRouter>
        </QueryClientProvider>
      </PluginPinsProvider>
    )
    return Outer ? <Outer>{tree}</Outer> : tree
  }

  return { queryClient, ...render(ui, { ...opts.renderOptions, wrapper: Providers }) }
}
