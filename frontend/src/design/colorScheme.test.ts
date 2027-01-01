import { describe, expect, it } from 'vitest'
import { THEMES, readCss } from './cssThemeKit'

/**
 * Native widgets — the open list of a <select>, scrollbars, date pickers —
 * are drawn by the browser in the page's `color-scheme`, not from the
 * palette. Without a per-theme value they follow the OS preference, so a dark
 * console on a light OS opened a light, system-styled dropdown (issue #442).
 * Every theme block in tokens.css therefore declares its own scheme.
 */

function schemeOf(header: string): string | undefined {
  const css = readCss('tokens.css')
  const start = css.indexOf(header)
  if (start === -1) throw new Error(`tokens.css has no "${header}" block`)
  const block = css.slice(start + header.length, css.indexOf('}', start))
  return /(?:^|[;\s])color-scheme\s*:\s*([^;]+);/.exec(block)?.[1].trim()
}

const DARK_THEMES: readonly string[] = ['dark', 'peat', 'tallow']

describe('color-scheme per theme', () => {
  it('declares light for the default (light) palette', () => {
    expect(schemeOf(':root {')).toBe('light')
  })

  it.each(THEMES)('declares a scheme matching the %s palette', (theme) => {
    expect(schemeOf(`html[data-theme="${theme}"] {`)).toBe(
      DARK_THEMES.includes(theme) ? 'dark' : 'light',
    )
  })
})
