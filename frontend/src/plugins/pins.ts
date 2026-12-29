import { useCallback, useEffect, useState } from 'react'
import { useOptionalAuth } from '../auth/AuthProvider'

export type PluginPinPreferences = {
  pages: string[]
  plugins: string[]
}

const PINS_CHANGED = 'ainsel-plugin-pins-changed'
const STORAGE_PREFIX = 'ainsel.plugin-pins.'

function storageKey(operator: string): string {
  return `${STORAGE_PREFIX}${encodeURIComponent(operator)}`
}

function stringList(value: unknown): string[] {
  if (!Array.isArray(value)) return []
  return [...new Set(value.filter((item): item is string => typeof item === 'string'))]
}

function normalizePreferences(value: unknown): PluginPinPreferences {
  if (!value || typeof value !== 'object') return { pages: [], plugins: [] }
  const candidate = value as Record<string, unknown>
  return {
    pages: stringList(candidate.pages),
    plugins: stringList(candidate.plugins),
  }
}

export function readPluginPins(operator: string): PluginPinPreferences {
  try {
    const raw = localStorage.getItem(storageKey(operator))
    if (!raw) return { pages: [], plugins: [] }
    return normalizePreferences(JSON.parse(raw))
  } catch {
    // A disabled or malformed localStorage should not break the console shell.
    return { pages: [], plugins: [] }
  }
}

function writePluginPins(operator: string, preferences: PluginPinPreferences): void {
  const normalized = normalizePreferences(preferences)
  try {
    localStorage.setItem(storageKey(operator), JSON.stringify(normalized))
  } catch {
    // Keep the in-memory update even when storage is unavailable.
  }
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new Event(PINS_CHANGED))
  }
}

/**
 * Read and update plugin pins for one console operator. Page pins use canonical
 * `/p/<id><path>` keys; plugin pins use the plugin id. The same store is used by
 * the spine and the plugin workspace so both controls update together.
 */
export function usePluginPins(operator?: string) {
  const auth = useOptionalAuth()
  const scope = operator ?? (auth?.mode === 'none' ? 'no auth' : (auth?.user?.username ?? 'anon'))
  const [preferences, setPreferences] = useState<PluginPinPreferences>(() => readPluginPins(scope))

  useEffect(() => {
    const refresh = () => setPreferences(readPluginPins(scope))
    const onStorage = (event: StorageEvent) => {
      if (event.key === null || event.key === storageKey(scope)) refresh()
    }
    refresh()
    window.addEventListener(PINS_CHANGED, refresh)
    window.addEventListener('storage', onStorage)
    return () => {
      window.removeEventListener(PINS_CHANGED, refresh)
      window.removeEventListener('storage', onStorage)
    }
  }, [scope])

  const togglePlugin = useCallback(
    (pluginId: string) => {
      const current = readPluginPins(scope)
      const plugins = current.plugins.includes(pluginId)
        ? current.plugins.filter((id) => id !== pluginId)
        : [...current.plugins, pluginId]
      writePluginPins(scope, { ...current, plugins })
    },
    [scope],
  )

  const togglePage = useCallback(
    (to: string, pluginId?: string, siblingPages: readonly string[] = []) => {
      const current = readPluginPins(scope)
      const pluginPinned = Boolean(pluginId && current.plugins.includes(pluginId))
      // If the whole plugin is pinned, materialize its other pages before
      // removing the plugin pin. This makes unpinning one page leave the
      // other pages pinned instead of silently unpinning the whole plugin.
      const plugins = pluginPinned
        ? current.plugins.filter((id) => id !== pluginId)
        : current.plugins
      const pages = pluginPinned
        ? [
            ...new Set([
              ...current.pages.filter((page) => page !== to),
              ...siblingPages.filter((page) => page !== to),
            ]),
          ]
        : current.pages.includes(to)
          ? current.pages.filter((page) => page !== to)
          : [...current.pages, to]
      writePluginPins(scope, { pages, plugins })
    },
    [scope],
  )

  return {
    pagePins: preferences.pages,
    pluginPins: preferences.plugins,
    togglePage,
    togglePlugin,
  }
}
