import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from 'react'

type PluginPinsContextValue = {
  /** Ids of the plugins the operator starred, in the order they were starred. */
  starred: string[]
  isStarred: (pluginId: string) => boolean
  toggle: (pluginId: string) => void
}

const PluginPinsContext = createContext<PluginPinsContextValue | null>(null)
const STORAGE_PREFIX = 'ainsel.plugin-pins.'

// eslint-disable-next-line react-refresh/only-export-components
export function pluginPinsStorageKey(operator: string): string {
  return `${STORAGE_PREFIX}${encodeURIComponent(operator)}`
}

function strings(value: unknown): string[] {
  if (!Array.isArray(value)) return []
  return value.filter((entry): entry is string => typeof entry === 'string')
}

// A page route `/p/<id>` or `/p/<id>/<path>` names its plugin.
function pluginOfPage(route: string): string | undefined {
  const match = /^\/p\/([^/]+)/.exec(route)
  return match?.[1]
}

/**
 * The starred plugins for one operator. Stars used to be kept per page as
 * well (`pages`); a starred page now stars its plugin, so nobody loses one.
 */
function readStarred(operator: string): string[] {
  try {
    const raw = localStorage.getItem(pluginPinsStorageKey(operator))
    if (!raw) return []
    const value: unknown = JSON.parse(raw)
    if (!value || typeof value !== 'object') return []
    const record = value as Record<string, unknown>
    const fromPages = strings(record.pages).flatMap((route) => pluginOfPage(route) ?? [])
    return [...new Set([...strings(record.plugins), ...fromPages])]
  } catch {
    // Malformed JSON and unavailable storage must not break the console.
    return []
  }
}

function writeStarred(operator: string, starred: string[]): void {
  try {
    localStorage.setItem(pluginPinsStorageKey(operator), JSON.stringify({ plugins: starred }))
  } catch {
    // Keep the in-memory preference working when storage is unavailable.
  }
}

/**
 * Per-browser, per-operator plugin stars shared by the spine and the plugin
 * tab strip. A star is for a whole plugin: a starred plugin gets one entry in
 * the spine's Plugins section. The provider lives above both surfaces so
 * starring updates the spine at once, without a server preference API.
 */
export function PluginPinsProvider({
  operator,
  children,
}: {
  operator: string
  children: ReactNode
}) {
  const [starred, setStarred] = useState<string[]>(() => readStarred(operator))

  useEffect(() => {
    setStarred(readStarred(operator))
    const onStorage = (event: StorageEvent) => {
      if (event.key === pluginPinsStorageKey(operator)) setStarred(readStarred(operator))
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [operator])

  const toggle = useCallback(
    (pluginId: string) => {
      setStarred((current) => {
        const next = current.includes(pluginId)
          ? current.filter((id) => id !== pluginId)
          : [...current, pluginId]
        writeStarred(operator, next)
        return next
      })
    },
    [operator],
  )

  const isStarred = useCallback((pluginId: string) => starred.includes(pluginId), [starred])

  const value = useMemo(() => ({ starred, isStarred, toggle }), [starred, isStarred, toggle])

  return <PluginPinsContext.Provider value={value}>{children}</PluginPinsContext.Provider>
}

// eslint-disable-next-line react-refresh/only-export-components
export function usePluginPinsContext(): PluginPinsContextValue {
  const context = useContext(PluginPinsContext)
  if (!context) throw new Error('usePluginPinsContext must be used within <PluginPinsProvider>')
  return context
}
