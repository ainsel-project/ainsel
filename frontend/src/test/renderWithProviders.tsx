import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, type RenderOptions } from '@testing-library/react'
import { MemoryRouter, type MemoryRouterProps } from 'react-router-dom'
import { PluginPinsProvider } from '../plugins/pluginPins'
import type { ReactElement } from 'react'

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

  const wrapped = (
    <PluginPinsProvider operator="testuser">
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={[opts.route ?? '/']} {...opts.routerProps}>
          {ui}
        </MemoryRouter>
      </QueryClientProvider>
    </PluginPinsProvider>
  )

  return { queryClient, ...render(wrapped, opts.renderOptions) }
}
