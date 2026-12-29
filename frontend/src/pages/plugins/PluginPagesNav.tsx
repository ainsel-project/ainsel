import { Link, useLocation } from 'react-router-dom'
import type { PluginManifest } from '@ainsel/plugin-sdk'
import { activeNavPath, pluginPages, pluginTabs } from '../../plugins/registry'
import { usePluginPinsContext } from '../../plugins/pluginPins'
import './PluginsWorkspace.css'

type PluginPagesNavProps = {
  plugin: { id: string; manifest: PluginManifest }
  isAdmin: boolean
}

type PluginPinToggleProps = {
  label: string
  pinned: boolean
  onClick: () => void
  className?: string
}

function PluginPinToggle({ label, pinned, onClick, className }: PluginPinToggleProps) {
  const action = `${pinned ? 'Unpin' : 'Pin'} ${label}`
  return (
    <button
      type="button"
      className={['plugin-pin-toggle', className].filter(Boolean).join(' ')}
      aria-label={action}
      aria-pressed={pinned}
      title={action}
      onClick={onClick}
    >
      <span aria-hidden="true">{pinned ? '★' : '☆'}</span>
    </button>
  )
}

/**
 * The tab strip of one plugin's area — its own pages plus, for admins, a
 * built-in `Plugin` tab back to the plugin's detail page. Rendered at the
 * top of the plugin detail and above every plugin page, so both surfaces
 * share one navigation metaphor and a subpage is never a dead end.
 *
 * Tabs are link-backed and deep-linkable. Pin buttons sit beside, not inside,
 * those links and share the per-operator preferences used by the main spine.
 * Active state uses the same most-specific-match rule as the sidebar.
 */
export function PluginPagesNav({ plugin, isAdmin }: PluginPagesNavProps) {
  const location = useLocation()
  const { pins, togglePage, togglePlugin } = usePluginPinsContext()
  const entries = pluginTabs(plugin, isAdmin)
  const pages = pluginPages(plugin, isAdmin)
  const allPages = pluginPages(plugin, true)
  if (entries.length === 0) return null
  const activePath = activeNavPath(entries, location.pathname)
  const pluginName = plugin.manifest.displayName || plugin.id
  const wholePinned = pins.plugins.includes(plugin.id)
  const pageKeys = allPages.map((entry) => entry.to)

  return (
    <div className="tabs plugin-tabs" role="tablist" aria-label="Plugin sections">
      {entries.map((entry) => {
        const selected = entry.to === activePath
        const pagePinned = pins.plugins.includes(entry.pluginId) || pins.pages.includes(entry.to)
        const pageName = entry.label || entry.to
        return (
          <div className="plugin-tab" key={entry.to}>
            <Link
              to={entry.to}
              role="tab"
              aria-selected={selected}
              className={selected ? 'tab active' : 'tab'}
            >
              {entry.label}
            </Link>
            {entry.pagePath !== undefined ? (
              <PluginPinToggle
                label={`${pageName} page`}
                pinned={pagePinned}
                onClick={() => togglePage(entry.pluginId, entry.to, pageKeys)}
              />
            ) : null}
          </div>
        )
      })}
      {pages.length > 0 ? (
        <PluginPinToggle
          className="plugin-pin-all"
          label={`all ${pluginName} pages`}
          pinned={wholePinned}
          onClick={() => togglePlugin(plugin.id, pageKeys)}
        />
      ) : null}
    </div>
  )
}
