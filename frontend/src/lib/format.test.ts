import { describe, expect, it } from 'vitest'
import { formatToolDuration } from './format'

describe('formatToolDuration', () => {
  it('reads milliseconds, then tenths, then whole seconds and minutes', () => {
    expect(formatToolDuration(84)).toBe('84ms')
    expect(formatToolDuration(999)).toBe('999ms')
    expect(formatToolDuration(1000)).toBe('1.0s')
    expect(formatToolDuration(3299)).toBe('3.2s')
    expect(formatToolDuration(9999)).toBe('9.9s')
    expect(formatToolDuration(42_000)).toBe('42s')
    expect(formatToolDuration(125_000)).toBe('2m 05s')
  })
})
