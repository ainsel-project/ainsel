import { Link } from 'react-router-dom'
import { usePlatformEgress, useSavePlatformEgress } from '../../api/egress'
import { usePluginCallerContext } from '../../api/plugins'
import { EgressListEditor, EgressNotEnforcedNotice } from '../../components/egress/EgressListEditor'
import { Notice } from '../../primitives/Notice'
import { Titleblock } from '../../layout/Titleblock'

/** Settings → Egress: the platform-wide HTTPS allow-list (admins edit). */
export function EgressSettings() {
  const { data, isLoading, error } = usePlatformEgress()
  const { data: callerContext } = usePluginCallerContext()
  const save = useSavePlatformEgress()
  const isAdmin = callerContext?.isAdmin === true

  return (
    <>
      <Titleblock
        crumbs={
          <>
            Setup / <Link to="/settings">Settings</Link> / <b>Egress</b>
          </>
        }
        title={<>Egress</>}
      />
      <div className="page panel-stack">
        <p className="hint">
          Which HTTPS destinations agent tasks may reach. A domain matches itself and all its
          subdomains. Groups and agents can only narrow this list, never widen it.
        </p>
        {isLoading ? <p className="label">Loading…</p> : null}
        {error ? <Notice variant="err">Failed to load the platform egress list.</Notice> : null}
        {data ? (
          <>
            <EgressNotEnforcedNotice enforced={data.enforced} />
            {isAdmin ? null : (
              <Notice variant="warn">Only admins can change the platform list.</Notice>
            )}
            <EgressListEditor
              title="Platform allow-list"
              rule={data.platform}
              presetDomains={data.presets}
              readOnly={!isAdmin}
              onSave={(body) => save.mutateAsync(body)}
            />
          </>
        ) : null}
      </div>
    </>
  )
}
