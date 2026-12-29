import { Link, useLocation } from 'react-router-dom'
import type { PluginManifest } from '@ainsel/plugin-sdk'
import { activeNavPath, pluginPages, pluginTabs } from '../../plugins/registry'
import { usePluginPinsContext } from '../../plugins/pluginPins'
import './PluginsWorkspace.css'

type PluginPagesNavProps = {
  plugin: { id: string; manifest: PluginManifest }
  isAdmin: boolean
}

/**
 * The tab strip of one plugin's area — its own pages plus, for admins, a
 * built-in `Plugin` tab back to the plugin's detail page. Rendered at the
 * top of the plugin detail and above every plugin page, so both surfaces
 * share one navigation metaphor and a subpage is never a dead end.
 *
 * Tabs are link-backed and deep-linkable. One star at the end stars the whole
 * plugin: a starred plugin gets one entry in the spine's Plugins section. There
 * is no star per page. Active state uses the same most-specific-match rule as
 * the sidebar.
 */
export function PluginPagesNav({ plugin, isAdmin }: PluginPagesNavProps) {
  const location = useLocation()
  const { isStarred, toggle } = usePluginPinsContext()
  const entries = pluginTabs(plugin, isAdmin)
  const pages = pluginPages(plugin, isAdmin)
  if (entries.length === 0) return null
  const activePath = activeNavPath(entries, location.pathname)
  const pluginName = plugin.manifest.displayName || plugin.id
  const starred = isStarred(plugin.id)
  const action = `${starred ? 'Unstar' : 'Star'} ${pluginName}`

  return (
    <div className="tabs plugin-tabs" role="tablist" aria-label="Plugin sections">
      {entries.map((entry) => {
        const selected = entry.to === activePath
        return (
          <Link
            key={entry.to}
            to={entry.to}
            role="tab"
            aria-selected={selected}
            className={selected ? 'tab active' : 'tab'}
          >
            {entry.label}
          </Link>
        )
      })}
      {pages.length > 0 ? (
        <button
          type="button"
          className="plugin-star"
          aria-label={action}
          aria-pressed={starred}
          title={action}
          onClick={() => toggle(plugin.id)}
        >
          <span aria-hidden="true">{starred ? '★' : '☆'}</span>
        </button>
      ) : null}
    </div>
  )
}
