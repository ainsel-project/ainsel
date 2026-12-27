import { useMemo, useState, type ReactNode } from 'react'
import { Button } from '../../../primitives/Button'
import { Input } from '../../../primitives/Input'
import { copy } from '../../../utils/clipboard'
import { ToggleGroup } from './ToggleGroup'
import './EventView.css'

type Row = {
  path: string
  depth: number
  name: string
  value: unknown
  /** Set on containers that have children. */
  expanded?: boolean
}

const ROOT = '$'
/** Top-level objects up to this size start expanded. */
const AUTO_EXPAND_MAX = 12

function isContainer(value: unknown): value is object {
  return typeof value === 'object' && value !== null
}

function childPath(parent: string, key: string): string {
  return `${parent}/${encodeURIComponent(key)}`
}

function rootEntries(payload: unknown): [string, unknown][] {
  return isContainer(payload) ? Object.entries(payload) : [['value', payload]]
}

function containerPaths(payload: unknown): string[] {
  const paths: string[] = []
  const walk = (value: unknown, path: string) => {
    if (!isContainer(value)) return
    paths.push(path)
    for (const [key, child] of Object.entries(value)) walk(child, childPath(path, key))
  }
  walk(payload, ROOT)
  return paths
}

/** Rows to paint. While searching, every match is shown with its ancestors, and
 *  a container whose own name matches brings its whole subtree along. */
function visibleRows(payload: unknown, open: ReadonlySet<string>, query: string) {
  let matches = 0
  const walk = (
    [name, value]: [string, unknown],
    parent: string,
    depth: number,
    inMatch: boolean,
  ): Row[] => {
    const path = childPath(parent, name)
    const container = isContainer(value)
    const hit =
      query !== '' &&
      (name.toLowerCase().includes(query) ||
        (!container && String(value).toLowerCase().includes(query)))
    if (hit) matches++
    const entries = container ? Object.entries(value) : []
    const expanded = query !== '' || open.has(path)
    const children = expanded
      ? entries.flatMap((entry) => walk(entry, path, depth + 1, inMatch || hit))
      : []
    if (query !== '' && !hit && !inMatch && children.length === 0) return []
    return [
      { path, depth, name, value, expanded: entries.length > 0 ? expanded : undefined },
      ...children,
    ]
  }
  const rows = rootEntries(payload).flatMap((entry) => walk(entry, ROOT, 0, false))
  return { rows, matches }
}

function highlight(text: string, query: string): ReactNode {
  const lower = text.toLowerCase()
  // Lower-casing can change a string's length, which would shift every offset.
  if (query === '' || lower.length !== text.length) return text
  const parts: ReactNode[] = []
  let from = 0
  for (let at = lower.indexOf(query); at >= 0; at = lower.indexOf(query, from)) {
    parts.push(text.slice(from, at))
    parts.push(<mark key={at}>{text.slice(at, at + query.length)}</mark>)
    from = at + query.length
  }
  parts.push(text.slice(from))
  return parts
}

function describe(value: object): string {
  const n = Object.keys(value).length
  const noun = Array.isArray(value) ? 'item' : 'field'
  return `${n} ${noun}${n === 1 ? '' : 's'}`
}

function CopyButton({ text, label, title }: { text: () => string; label: string; title?: string }) {
  const [state, setState] = useState<'idle' | 'copied' | 'failed'>('idle')
  return (
    <Button
      size="sm"
      aria-label={title}
      onBlur={() => setState('idle')}
      onClick={async () => setState((await copy(text())) ? 'copied' : 'failed')}
    >
      {state === 'copied' ? 'Copied' : state === 'failed' ? 'Copy failed' : label}
    </Button>
  )
}

/** The event payload as a searchable field tree, or as the raw JSON. */
export function PayloadViewer({ payload }: { payload: unknown }) {
  const [view, setView] = useState<'fields' | 'raw'>('fields')
  const [search, setSearch] = useState('')
  const [open, setOpen] = useState<ReadonlySet<string>>(
    () =>
      new Set(
        rootEntries(payload)
          .filter(([, v]) => isContainer(v) && Object.keys(v).length <= AUTO_EXPAND_MAX)
          .map(([key]) => childPath(ROOT, key)),
      ),
  )
  const query = search.trim().toLowerCase()
  const { rows, matches } = useMemo(() => visibleRows(payload, open, query), [payload, open, query])
  const raw = useMemo(() => JSON.stringify(payload, null, 2), [payload])

  const toggle = (path: string) =>
    setOpen((prev) => {
      const next = new Set(prev)
      if (!next.delete(path)) next.add(path)
      return next
    })

  return (
    <div>
      <div className="payload-toolbar">
        <ToggleGroup
          label="Payload view"
          options={[
            { value: 'fields', label: 'Fields' },
            { value: 'raw', label: 'Raw' },
          ]}
          value={view}
          onChange={setView}
        />
        {view === 'fields' ? (
          <>
            <Input
              type="search"
              placeholder="Search keys and values…"
              aria-label="Search payload"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
            <span className="text-muted text-sm" role="status">
              {query !== '' ? `${matches} ${matches === 1 ? 'match' : 'matches'}` : ''}
            </span>
            {query === '' ? (
              <>
                <Button size="sm" onClick={() => setOpen(new Set(containerPaths(payload)))}>
                  Expand all
                </Button>
                <Button size="sm" onClick={() => setOpen(new Set())}>
                  Collapse all
                </Button>
              </>
            ) : null}
          </>
        ) : null}
        <CopyButton label="Copy JSON" text={() => raw} />
      </div>
      <div className="scroll-cap">
        {view === 'raw' ? (
          <pre className="code">
            <code>{raw}</code>
          </pre>
        ) : rows.length === 0 ? (
          <div className="hint">
            {query !== '' ? 'Nothing matches this search.' : 'The payload is empty.'}
          </div>
        ) : (
          rows.map((row) => (
            <div key={row.path} className="payload-row" style={{ paddingLeft: 4 + row.depth * 18 }}>
              {row.expanded !== undefined ? (
                <button
                  type="button"
                  className="payload-toggle"
                  aria-expanded={row.expanded}
                  aria-label={`Toggle ${row.name}`}
                  disabled={query !== ''}
                  onClick={() => toggle(row.path)}
                >
                  {row.expanded ? '▾' : '▸'}
                </button>
              ) : (
                <span className="payload-toggle" />
              )}
              <span className="payload-key">{highlight(row.name, query)}</span>
              {isContainer(row.value) ? (
                <span className="payload-value text-muted">{describe(row.value)}</span>
              ) : (
                <span className={`payload-value ${typeof row.value}`}>
                  {highlight(String(row.value), query)}
                </span>
              )}
              <CopyButton
                label="Copy"
                title={`Copy ${row.name}`}
                text={() =>
                  isContainer(row.value) ? JSON.stringify(row.value, null, 2) : String(row.value)
                }
              />
            </div>
          ))
        )}
      </div>
    </div>
  )
}
