import { describe, expect, it } from 'vitest'
import { holdUnread, isUnreadHeld, releaseUnread } from './unreadHold'

describe('unreadHold', () => {
  it('holds a chat until it is released', () => {
    expect(isUnreadHeld('c1')).toBe(false)
    holdUnread('c1')
    expect(isUnreadHeld('c1')).toBe(true)
    expect(isUnreadHeld('c2')).toBe(false)
    releaseUnread('c1')
    expect(isUnreadHeld('c1')).toBe(false)
  })
})
