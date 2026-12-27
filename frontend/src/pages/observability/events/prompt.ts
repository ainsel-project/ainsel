/**
 * Reads back the prompt the runner builds for an event
 * (pi/pi-extensions/ainsel-runner/src/prompt.ts):
 *
 *     <event>
 *       type: pull_request.opened
 *       …
 *     </event>
 *
 *     Handle the pull_request.opened on org/repo!1.
 *
 *     The full raw event payload:
 *
 *     <event-data>
 *     { … }
 *     </event-data>
 */
export type EventPrompt = {
  fields: { key: string; value: string }[]
  instruction: string
  /** Absent when the prompt carried no payload. `cutChars` is how much the
   *  runner removed from its middle to respect the size cap. */
  payload?: { cutChars: number }
}

const HEADER = /^<event>\n([\s\S]*?)\n<\/event>\n*/
const PAYLOAD =
  /(?:^|\n)(?:The full raw event payload:\n+)?<event-data>\n([\s\S]*)\n<\/event-data>\s*$/
const CUT = /\n\.\.\. \[truncated (\d+) chars\] \.\.\.\n/

/** Null for anything that is not such a prompt; show that as plain text. */
export function parseEventPrompt(text: string): EventPrompt | null {
  const header = HEADER.exec(text)
  if (!header) return null

  const fields: EventPrompt['fields'] = []
  for (const line of header[1].split('\n')) {
    const field = /^\s*([a-z_]+):(.*)$/.exec(line)
    if (!field) return null
    fields.push({ key: field[1], value: field[2].trim() })
  }

  const body = text.slice(header[0].length)
  const payload = PAYLOAD.exec(body)
  if (!payload) return { fields, instruction: body.trim() }
  return {
    fields,
    instruction: body.slice(0, payload.index).trim(),
    payload: { cutChars: Number(CUT.exec(payload[1])?.[1] ?? 0) },
  }
}
