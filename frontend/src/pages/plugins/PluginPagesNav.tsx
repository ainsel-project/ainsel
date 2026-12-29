import { useLocation } from 'react-router-dom'
import type { PluginManifest } from '@ainsel/plugin-sdk'
import { activeNavPath, pluginPages, pluginTabs } from '../../plugins/registry'
import { usePluginPins } from '../../plugins/pins'
import { Button } from '../../primitives/Button'
import { Tabs } from '../../primitives/Tabs'
import './PluginPagesNav.css'

type PluginPagesNavProps = {
  plugin: { id: string; manifest: PluginManifest }
  isAdmin: boolean
  operator?: string
}

function PinButton({
  label,
  pinned,
  onClick,
  className,
}: {
  label: string
  pinned: boolean
  onClick: () => void
  className?: string
}) {
  return (
    <Button
      variant="ghost"
      size="sm"
      className={className}
      aria-label={`${pinned ? 'Unpin' : 'Pin'} ${label} in sidebar`}
      aria-pressed={pinned}
      onClick={onClick}
    >
      {pinned ? 'Unpin' : 'Pin'}
    </Button>
  )
}

/**
 * The tab strip of one plugin's area — its own pages plus, for admins, a
 * built-in `Plugin` tab back to the plugin's detail page. Rendered at the
 * top of the plugin detail and above every plugin page, so both surfaces
 * share one navigation metaphor and a subpage is never a dead end.
 *
 * Tabs are link-backed (`Tabs` renders `<Link role="tab">` for entries with
 * a `to`), so they stay deep-linkable and openable in a new tab. Active
 * state uses the same most-specific-match rule the sidebar entries have
 * (activeNavPath): a root page never double-highlights on a nested path,
 * and deep links keep their page highlighted. Pin buttons sit beside the
 * link-backed tabs (never inside the links), with a whole-plugin control
 * available on both plugin surfaces.
 */
export function PluginPagesNav({ plugin, isAdmin, operator }: PluginPagesNavProps) {
  const location = useLocation()
  const { pagePins, pluginPins, togglePage, togglePlugin } = usePluginPins(operator)
  const pages = pluginPages(plugin, isAdmin)
  const entries = pluginTabs(plugin, isAdmin)
  if (entries.length === 0) return null
  const activePath = activeNavPath(entries, location.pathname)
  const pageRoutes = new Set(pages.map((entry) => entry.to))
  const pluginPinned = pluginPins.includes(plugin.id)
  const tabs = entries.map((entry) => {
    const isPage = pageRoutes.has(entry.to)
    const pinned = isPage && (pluginPinned || pagePins.includes(entry.to))
    return {
      value: entry.to,
      label: entry.label,
      to: entry.to,
      action: isPage ? (
        <PinButton
          label={entry.label}
          pinned={pinned}
          className="tab-action"
          onClick={() =>
            togglePage(
              entry.to,
              plugin.id,
              pages.map((page) => page.to),
            )
          }
        />
      ) : undefined,
    }
  })

  return (
    <>
      {pages.length > 0 ? (
        <div className="plugin-pin-controls">
          <PinButton
            label={`${plugin.manifest.displayName || plugin.id} plugin`}
            pinned={pluginPinned}
            onClick={() => togglePlugin(plugin.id)}
          />
        </div>
      ) : null}
      <Tabs value={activePath ?? ''} tabs={tabs} aria-label="Plugin sections" />
    </>
  )
}
