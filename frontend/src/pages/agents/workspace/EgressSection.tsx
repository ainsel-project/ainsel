import { useAgentEgress, useSaveAgentEgress } from '../../../api/egress'
import {
  EgressListEditor,
  EgressNotEnforcedNotice,
  InheritedEgressRule,
} from '../../../components/egress/EgressListEditor'
import { Notice } from '../../../primitives/Notice'
import { Panel } from '../../../primitives/Panel'
import { SectionPage } from './SectionPage'
import { useWorkspaceAgent } from './workspaceAgent'

/** The sentence under "Effective": what a task of this agent can reach. */
function effectiveText(e: { allowAll: boolean; domains: string[] }): string {
  if (e.allowAll) return 'Can reach every HTTPS destination'
  if (e.domains.length === 0) return 'Nothing — every HTTPS destination is blocked'
  return ''
}

export function EgressSection() {
  const agent = useWorkspaceAgent()
  const { data, isLoading, error } = useAgentEgress(agent.id)
  const save = useSaveAgentEgress(agent.id)

  return (
    <SectionPage title="Egress">
      <div className="panel-stack">
        <p className="hint">
          Which HTTPS destinations this agent's tasks may reach. Higher levels are shown disabled;
          this agent can only narrow them. Changes reach a running task within 30 seconds.
        </p>
        {isLoading ? <p className="label">Loading…</p> : null}
        {error ? <Notice variant="err">Failed to load the egress lists.</Notice> : null}
        {data ? (
          <>
            <EgressNotEnforcedNotice enforced={data.enforced} />
            <InheritedEgressRule
              title="Platform"
              rule={data.platform}
              href="/settings/egress"
              linkLabel="Edit in Settings"
            />
            {data.groups.map((g) => (
              <InheritedEgressRule
                key={g.id}
                title={`Group ${g.name}`}
                rule={g.rule}
                href={`/groups/${encodeURIComponent(g.id)}`}
                linkLabel={`Edit group ${g.name}`}
              />
            ))}
            <EgressListEditor
              title="This agent"
              rule={data.agent}
              onSave={(body) => save.mutateAsync(body)}
            />
            <Panel title="Effective" className="cropped">
              <div className="egress-body">
                {effectiveText(data.effective) ? (
                  <p>{effectiveText(data.effective)}</p>
                ) : (
                  <ul>
                    {data.effective.domains.map((d) => (
                      <li key={d}>{d}</li>
                    ))}
                  </ul>
                )}
              </div>
            </Panel>
          </>
        ) : null}
      </div>
    </SectionPage>
  )
}
