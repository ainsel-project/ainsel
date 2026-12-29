import { useEffect, useState } from 'react'
import { Outlet, useLocation } from 'react-router-dom'
import { Spine } from './Spine'
import { PluginPinsProvider } from '../plugins/pluginPins'
import { RouteErrorBoundary } from './RouteErrorBoundary'
import { useAuth } from '../auth/AuthProvider'
import './Layout.css'

export function Layout() {
  const { user, mode } = useAuth()
  const location = useLocation()
  const [menuOpen, setMenuOpen] = useState(false)
  // In the agent and plugins workspaces the spine collapses to an icon rail;
  // the shell carries the same class so its grid track narrows to match (see
  // .shell.rail in Layout.css) instead of leaving a blank 236px column.
  const rail =
    location.pathname === '/agents' ||
    location.pathname.startsWith('/agents/') ||
    location.pathname === '/plugins' ||
    location.pathname.startsWith('/plugins/') ||
    location.pathname.startsWith('/p/')

  // Close the drawer whenever the route changes (mobile nav selection).
  useEffect(() => {
    setMenuOpen(false)
  }, [location.pathname])

  // Close the drawer on Escape and lock body scroll while it is open.
  useEffect(() => {
    if (!menuOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMenuOpen(false)
    }
    window.addEventListener('keydown', onKey)
    const prevOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      window.removeEventListener('keydown', onKey)
      document.body.style.overflow = prevOverflow
    }
  }, [menuOpen])

  const shellClasses = ['shell', menuOpen ? 'menu-open' : null, rail ? 'rail' : null]
    .filter(Boolean)
    .join(' ')

  const operator = mode === 'none' ? 'no auth' : (user?.username ?? 'anon')

  return (
    <PluginPinsProvider operator={operator}>
      <div className={shellClasses}>
        <a className="skip-link" href="#content">
          Skip to content
        </a>

        <header className="mobilebar">
          <button
            className="menu-btn"
            aria-label="Menu"
            aria-expanded={menuOpen}
            aria-controls="spine"
            onClick={() => setMenuOpen((v) => !v)}
          >
            <span className="menu-icon" aria-hidden="true" />
          </button>
          <span className="mobilebar-title">
            AInsel <em>Hub</em>
          </span>
        </header>

        <Spine operator={operator} open={menuOpen} onClose={() => setMenuOpen(false)} rail={rail} />
        <main id="content" className="canvas">
          {/* Keyed on the pathname so navigating to any other route resets the
            boundary (issue #283): a page that throws replaces only the routed
            content, the spine stays usable. */}
          <RouteErrorBoundary key={location.pathname}>
            <Outlet />
          </RouteErrorBoundary>
        </main>
      </div>
    </PluginPinsProvider>
  )
}
