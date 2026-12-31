import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { EGRESS_PRESETS, type EgressRule, type EgressRuleInput } from '../../api/egress'
import { Button } from '../../primitives/Button'
import { Check } from '../../primitives/Check'
import { Input } from '../../primitives/Input'
import { Notice } from '../../primitives/Notice'
import { Panel } from '../../primitives/Panel'
import { Tag } from '../../primitives/Tag'

/** Warning shown on every egress page when the proxy is not deployed. */
export function EgressNotEnforcedNotice({ enforced }: { enforced: boolean | undefined }) {
  if (enforced !== false) return null
  return (
    <Notice variant="warn">
      The egress proxy is off (chart value agentEgress.proxy.enabled), so these lists are stored but
      not enforced.
    </Notice>
  )
}

export const EMPTY_RULE_TEXT = 'Empty — allows every HTTPS destination at this level'

type EditorProps = {
  title: string
  rule: EgressRule | undefined
  /** Preset name → domains it stands for; shown next to each toggle. */
  presetDomains?: Record<string, string[]>
  /** Saves the draft; rejects with the API error (shown to the user). */
  onSave: (body: EgressRuleInput) => Promise<unknown>
  /** Viewing only: rows are disabled and there is no Save. */
  readOnly?: boolean
  /** Short note under the rows. */
  hint?: string
}

function sameList(a: string[], b: string[]) {
  return a.length === b.length && a.every((v, i) => v === b[i])
}

/** Editable allow-list: domain rows plus preset toggles and a Save button. */
export function EgressListEditor({
  title,
  rule,
  presetDomains,
  onSave,
  readOnly = false,
  hint,
}: EditorProps) {
  const [domains, setDomains] = useState<string[]>([])
  const [presets, setPresets] = useState<string[]>([])
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)

  const storedDomains = rule?.domains
  const storedPresets = rule?.presets
  useEffect(() => {
    setDomains(storedDomains ?? [])
    setPresets(storedPresets ?? [])
  }, [storedDomains, storedPresets])

  const cleaned = domains.map((d) => d.trim()).filter(Boolean)
  const dirty =
    !!rule &&
    (!sameList(cleaned, rule.domains) || !sameList([...presets].sort(), [...rule.presets].sort()))
  const isEmpty = cleaned.length === 0 && presets.length === 0

  const togglePreset = (name: string, on: boolean) => {
    setSaved(false)
    setPresets((cur) => (on ? [...cur, name] : cur.filter((p) => p !== name)).sort())
  }

  const save = async () => {
    setSaving(true)
    setError(null)
    setSaved(false)
    try {
      await onSave({ domains: cleaned, presets })
      setSaved(true)
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Saving failed')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Panel title={title} className="cropped">
      <div className="egress-body">
        {isEmpty ? <p className="hint">{EMPTY_RULE_TEXT}</p> : null}
        <div className="egress-rows">
          {domains.map((d, i) => (
            <div className="egress-row" key={i}>
              <Input
                aria-label={`Domain ${i + 1}`}
                value={d}
                disabled={readOnly}
                placeholder="example.com"
                onChange={(e) => {
                  setSaved(false)
                  setDomains((cur) => cur.map((v, j) => (j === i ? e.target.value : v)))
                }}
              />
              {readOnly ? null : (
                <Button
                  size="sm"
                  aria-label={`Remove domain ${i + 1}`}
                  onClick={() => {
                    setSaved(false)
                    setDomains((cur) => cur.filter((_, j) => j !== i))
                  }}
                >
                  Remove
                </Button>
              )}
            </div>
          ))}
        </div>
        {readOnly ? null : (
          <div>
            <Button size="sm" onClick={() => setDomains((cur) => [...cur, ''])}>
              ＋ Add domain
            </Button>
          </div>
        )}
        <div className="egress-presets">
          {EGRESS_PRESETS.map((name) => (
            <div className="egress-preset" key={name}>
              <Check
                aria-label={`Preset ${name}`}
                checked={presets.includes(name)}
                disabled={readOnly}
                onChange={(on) => togglePreset(name, on)}
              />
              <span>{name}</span>
              {presetDomains?.[name] ? (
                <span className="hint">{presetDomains[name].join(', ')}</span>
              ) : null}
            </div>
          ))}
        </div>
        {hint ? <p className="hint">{hint}</p> : null}
        {error ? <Notice variant="err">{error}</Notice> : null}
        {saved ? <Notice>Saved.</Notice> : null}
        {readOnly ? null : (
          <div>
            <Button variant="primary" onClick={save} disabled={saving || !dirty}>
              {saving ? 'Saving…' : 'Save'}
            </Button>
          </div>
        )}
      </div>
    </Panel>
  )
}

type InheritedProps = {
  title: string
  rule: EgressRule | undefined
  href: string
  linkLabel: string
}

/** A higher level, shown as disabled rows with a link to where it is edited. */
export function InheritedEgressRule({ title, rule, href, linkLabel }: InheritedProps) {
  const domains = rule?.domains ?? []
  const presets = rule?.presets ?? []
  return (
    <Panel title={title} className="cropped" right={<Link to={href}>{linkLabel}</Link>}>
      <div className="egress-body">
        {domains.length === 0 && presets.length === 0 ? (
          <p className="hint">{EMPTY_RULE_TEXT}</p>
        ) : null}
        <div className="egress-rows">
          {domains.map((d) => (
            <div className="egress-row" key={d}>
              <Input aria-label={`${title} domain ${d}`} value={d} disabled readOnly />
            </div>
          ))}
        </div>
        {presets.length > 0 ? (
          <div className="egress-row">
            {presets.map((p) => (
              <Tag key={p}>{`preset ${p}`}</Tag>
            ))}
          </div>
        ) : null}
      </div>
    </Panel>
  )
}
