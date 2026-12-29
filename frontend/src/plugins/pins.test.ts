import { act, renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it } from 'vitest'
import { readPluginPins, usePluginPins } from './pins'

beforeEach(() => localStorage.clear())

describe('plugin pins', () => {
  it('returns empty preferences for malformed stored JSON', () => {
    localStorage.setItem('ainsel.plugin-pins.kim', '{not json')
    expect(readPluginPins('kim')).toEqual({ pages: [], plugins: [] })
  })

  it('shares updates between hooks for one operator without leaking to another', () => {
    const first = renderHook(() => usePluginPins('kim'))
    const second = renderHook(() => usePluginPins('kim'))
    const other = renderHook(() => usePluginPins('other'))

    act(() => first.result.current.togglePage('/p/memory'))

    expect(second.result.current.pagePins).toEqual(['/p/memory'])
    expect(other.result.current.pagePins).toEqual([])
  })

  it('toggles whole-plugin ids independently of page pins', () => {
    const { result } = renderHook(() => usePluginPins('kim'))
    act(() => result.current.togglePlugin('memory'))
    expect(result.current.pluginPins).toEqual(['memory'])
    act(() => result.current.togglePlugin('memory'))
    expect(result.current.pluginPins).toEqual([])
  })
})
