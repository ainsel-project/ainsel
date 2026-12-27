import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { PayloadViewer } from './PayloadViewer'

const payload = {
  action: 'opened',
  sender: { login: 'octocat', id: 7 },
  repository: { owner: { login: 'acme' }, private: true },
  'a/b': null,
}

const search = (value: string) =>
  fireEvent.change(screen.getByLabelText('Search payload'), { target: { value } })

describe('PayloadViewer', () => {
  const writeText = vi.fn()
  beforeEach(() => {
    writeText.mockReset().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
  })
  afterEach(() => vi.restoreAllMocks())

  it('shows fields with nested objects collapsible', () => {
    render(<PayloadViewer payload={payload} />)
    expect(screen.getByText('octocat')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Toggle sender' }))
    expect(screen.queryByText('octocat')).toBeNull()
  })

  it('expands and collapses everything', () => {
    render(<PayloadViewer payload={payload} />)
    expect(screen.queryByText('acme')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Expand all' }))
    expect(screen.getByText('acme')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Collapse all' }))
    expect(screen.queryByText('octocat')).toBeNull()
  })

  it('finds values inside collapsed objects and keeps their ancestors', () => {
    render(<PayloadViewer payload={payload} />)
    search('ACME')
    expect(screen.getByText('acme')).toBeInTheDocument()
    expect(screen.getByText('repository')).toBeInTheDocument()
    expect(screen.queryByText('action')).toBeNull()
    expect(screen.getByRole('status')).toHaveTextContent('1 match')
  })

  it('shows the whole subtree of a matching key', () => {
    render(<PayloadViewer payload={payload} />)
    search('sender')
    expect(screen.getByText('octocat')).toBeInTheDocument()
  })

  it('says so when nothing matches', () => {
    render(<PayloadViewer payload={payload} />)
    search('zzz')
    expect(screen.getByText('Nothing matches this search.')).toBeInTheDocument()
  })

  it('shows and copies the raw JSON', async () => {
    render(<PayloadViewer payload={payload} />)
    fireEvent.click(screen.getByRole('button', { name: 'Raw' }))
    expect(screen.getByText(/"login": "acme"/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Copy JSON' }))
    expect(writeText).toHaveBeenCalledWith(JSON.stringify(payload, null, 2))
    expect(await screen.findByText('Copied')).toBeInTheDocument()
  })

  it('copies a single field and reports a refused clipboard', async () => {
    writeText.mockRejectedValue(new Error('denied'))
    render(<PayloadViewer payload={payload} />)
    fireEvent.click(screen.getByRole('button', { name: 'Copy action' }))
    expect(writeText).toHaveBeenCalledWith('opened')
    expect(await screen.findByText('Copy failed')).toBeInTheDocument()
  })

  it('renders payloads that are not objects', () => {
    render(<PayloadViewer payload="ping" />)
    expect(screen.getByText('ping')).toBeInTheDocument()
  })
})
