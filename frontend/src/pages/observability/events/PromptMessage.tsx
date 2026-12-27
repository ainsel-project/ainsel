import { useMemo } from 'react'
import { parseEventPrompt, type EventPrompt } from './prompt'
import './EventView.css'

const FIELD_LABELS: Record<string, string> = {
  type: 'Event',
  repo: 'Repository',
  pr: 'Pull request',
  issue: 'Issue',
  actor: 'Triggered by',
  cron_trigger: 'Schedule',
  session_id: 'Chat session',
}

/** The fields worth a line: `org` repeats the repository, and the event id
 *  is the page the reader is on. */
function shownFields({ fields }: EventPrompt) {
  return fields.flatMap(({ key, value }) => {
    if (value === '' || key === 'org' || key === 'event_id') return []
    const number = key === 'pr' || key === 'issue'
    return [{ label: FIELD_LABELS[key] ?? key, value: number ? `#${value}` : value }]
  })
}

/** What started a turn: an event prompt as labelled fields, anything else as
 *  the text it is. */
export function PromptMessage({ text }: { text: string }) {
  const prompt = useMemo(() => parseEventPrompt(text), [text])
  if (!prompt) {
    return (
      <article className="transcript-user" aria-label="User">
        <div className="transcript-who">User</div>
        <p className="transcript-text">{text}</p>
      </article>
    )
  }
  return (
    <article className="transcript-user" aria-label="Event prompt">
      <dl className="prompt-fields">
        {shownFields(prompt).map((f) => (
          <div key={f.label}>
            <dt>{f.label}</dt>
            <dd>{f.value}</dd>
          </div>
        ))}
      </dl>
      {prompt.instruction !== '' ? <p className="transcript-text">{prompt.instruction}</p> : null}
      {prompt.payload ? (
        <p className="prompt-note">
          {prompt.payload.cutChars > 0
            ? `The agent also received the event payload, with ${prompt.payload.cutChars.toLocaleString('en-US')} characters cut from the middle. The full payload is below.`
            : 'The agent also received the event payload shown below.'}
        </p>
      ) : null}
      <details className="prompt-raw">
        <summary>Exact prompt</summary>
        <pre className="code">
          <code>{text}</code>
        </pre>
      </details>
    </article>
  )
}
