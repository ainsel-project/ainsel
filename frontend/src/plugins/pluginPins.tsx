import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from 'react'

export type PluginPins = {
  /** Canonical plugin-page routes, for example `/p/memory/memories`. */
  pages: string[]
  /** Whole-plugin pin IDs. */
  plugins: string[]
}

type PluginPinsContextValue = {
  pins: PluginPins
  togglePage: (pluginId: string, to: string, siblingPages: readonly string[]) => void
  togglePlugin: (pluginId: string, pageKeys: readonly string[]) => void
}

const PluginPinsContext = createContext<PluginPinsContextValue | null>(null)
const STORAGE_PREFIX = 'ainsel.plugin-pins.'
const EMPTY_PINS: PluginPins = { pages: [], plugins: [] }

// eslint-disable-next-line react-refresh/only-export-components
export function pluginPinsStorageKey(operator: string): string {
  return `${STORAGE_PREFIX}${encodeURIComponent(operator)}`
}

function stringArray(value: unknown): string[] {
  if (!Array.isArray(value)) return []
  return [...new Set(value.filter((entry): entry is string => typeof entry === 'string'))]
}

function readPins(operator: string): PluginPins {
  try {
    const raw = localStorage.getItem(pluginPinsStorageKey(operator))
    if (!raw) return EMPTY_PINS
    const value: unknown = JSON.parse(raw)
    if (!value || typeof value !== 'object') return EMPTY_PINS
    const record = value as Record<string, unknown>
    return { pages: stringArray(record.pages), plugins: stringArray(record.plugins) }
  } catch {
    // Malformed JSON and unavailable storage must not break the console.
    return EMPTY_PINS
  }
}

function writePins(operator: string, pins: PluginPins): void {
  try {
    localStorage.setItem(pluginPinsStorageKey(operator), JSON.stringify(pins))
  } catch {
    // Keep the in-memory preference working when storage is unavailable.
  }
}

/**
 * Per-browser, per-operator plugin pins shared by the spine and workspace tabs.
 * The provider lives above both surfaces so pinning a page updates the spine
 * immediately, without a server preference API.
 */
export function PluginPinsProvider({
  operator,
  children,
}: {
  operator: string
  children: ReactNode
}) {
  const [pins, setPins] = useState<PluginPins>(() => readPins(operator))

  useEffect(() => {
    setPins(readPins(operator))
    const onStorage = (event: StorageEvent) => {
      if (event.key === pluginPinsStorageKey(operator)) setPins(readPins(operator))
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [operator])

  const update = useCallback(
    (updater: (current: PluginPins) => PluginPins) => {
      setPins((current) => {
        const next = updater(current)
        writePins(operator, next)
        return next
      })
    },
    [operator],
  )

  const togglePage = useCallback(
    (pluginId: string, to: string, siblingPages: readonly string[]) => {
      update((current) => {
        const groupPinned = current.plugins.includes(pluginId)
        const pagePinned = groupPinned || current.pages.includes(to)
        if (!pagePinned) return { ...current, pages: [...current.pages, to] }

        if (!groupPinned) {
          return { ...current, pages: current.pages.filter((key) => key !== to) }
        }

        // Unpinning one page from a whole-plugin pin converts the other pages
        // to individual pins, so they stay pinned while this one is removed.
        const pages = new Set(current.pages.filter((key) => key !== to))
        for (const sibling of siblingPages) {
          if (sibling !== to) pages.add(sibling)
        }
        return {
          pages: [...pages],
          plugins: current.plugins.filter((id) => id !== pluginId),
        }
      })
    },
    [update],
  )

  const togglePlugin = useCallback(
    (pluginId: string, pageKeys: readonly string[]) => {
      update((current) => {
        const pinned = current.plugins.includes(pluginId)
        if (pinned) {
          const keysToRemove = new Set(pageKeys)
          return {
            ...current,
            pages: current.pages.filter((key) => !keysToRemove.has(key)),
            plugins: current.plugins.filter((id) => id !== pluginId),
          }
        }
        return { ...current, plugins: [...current.plugins, pluginId] }
      })
    },
    [update],
  )

  const value = useMemo(
    () => ({ pins, togglePage, togglePlugin }),
    [pins, togglePage, togglePlugin],
  )

  return <PluginPinsContext.Provider value={value}>{children}</PluginPinsContext.Provider>
}

// eslint-disable-next-line react-refresh/only-export-components
export function usePluginPinsContext(): PluginPinsContextValue {
  const context = useContext(PluginPinsContext)
  if (!context) throw new Error('usePluginPinsContext must be used within <PluginPinsProvider>')
  return context
}
