import { afterEach, describe, expect, it, vi } from 'vitest'
import { LS_PREFIX, persistedStore } from './storage'
import { boolPref } from './boolPref'
import { choicePref } from './choicePref'
import { rangePref } from './rangePref'

afterEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

describe('persistedStore', () => {
  it('preserves raw localStorage encodings for bool, choice, range, and removeWhen stores', () => {
    const b = boolPref('test.bool', false)
    expect(b.get()).toBe(false)
    b.set(true)
    expect(localStorage.getItem(`${LS_PREFIX}test.bool`)).toBe('1')
    b.set(false)
    expect(localStorage.getItem(`${LS_PREFIX}test.bool`)).toBe('0')

    const c = choicePref('test.choice', 'a', ['a', 'b'] as const)
    c.set('b')
    expect(localStorage.getItem(`${LS_PREFIX}test.choice`)).toBe('b')
    c.set('invalid')
    expect(c.get()).toBe('a')
    expect(localStorage.getItem(`${LS_PREFIX}test.choice`)).toBe('a')

    const r = rangePref('test.range', 5, 1, 10)
    r.set(99)
    expect(r.get()).toBe(10)
    expect(localStorage.getItem(`${LS_PREFIX}test.range`)).toBe('10')

    const list = persistedStore<string[]>('test.list', {
      parse: (raw) => (raw ? (JSON.parse(raw) as string[]) : []),
      serialize: JSON.stringify,
      removeWhen: (v) => v.length === 0,
    })
    list.set(['one'])
    expect(localStorage.getItem(`${LS_PREFIX}test.list`)).toBe('["one"]')
    list.set([])
    expect(localStorage.getItem(`${LS_PREFIX}test.list`)).toBeNull()
  })

  it('caches null initial values lazily without re-parsing on every get', () => {
    const parse = vi.fn((raw: string | null) => raw)
    const s = persistedStore<string | null>('test.nullable', {
      parse,
      serialize: (v) => v ?? '',
    })
    expect(parse).not.toHaveBeenCalled()
    expect(s.get()).toBeNull()
    expect(s.get()).toBeNull()
    expect(parse).toHaveBeenCalledTimes(1)
  })

  it('syncs across tabs only when crossTab is true', () => {
    const synced = persistedStore<string>('test.synced', {
      parse: (raw) => raw ?? 'init',
      serialize: (v) => v,
      crossTab: true,
    })
    const localOnly = persistedStore<string>('test.local', {
      parse: (raw) => raw ?? 'init',
      serialize: (v) => v,
      crossTab: false,
    })
    const syncedListener = vi.fn()
    const localListener = vi.fn()
    synced.subscribe(syncedListener)
    localOnly.subscribe(localListener)

    window.dispatchEvent(new StorageEvent('storage', { key: `${LS_PREFIX}test.synced`, newValue: 'remote' }))
    window.dispatchEvent(new StorageEvent('storage', { key: `${LS_PREFIX}test.local`, newValue: 'remote' }))

    expect(synced.get()).toBe('remote')
    expect(syncedListener).toHaveBeenCalledTimes(1)
    expect(localOnly.get()).toBe('init')
    expect(localListener).not.toHaveBeenCalled()
  })

  it('uses exact poseidon.* keys for codeTheme and fonts and normalizes retired fonts', async () => {
    vi.resetModules()
    localStorage.setItem('poseidon.codeTheme', 'github')
    localStorage.setItem('poseidon.font.sans', 'inter')
    localStorage.setItem('poseidon.font.mono', 'system')
    const { readCodeTheme } = await import('./codeTheme')
    const { applyFonts, monoStack, readMono, readSans, sansStack } = await import('./fonts')
    expect(readCodeTheme()).toBe('github')
    expect(readSans()).toBe('inter')
    expect(readMono()).toBe('system')

    // Retired font ids fall back cleanly both from storage and from explicit arguments (e.g. stale URLs).
    vi.resetModules()
    localStorage.setItem('poseidon.font.sans', 'geist')
    localStorage.setItem('poseidon.font.mono', 'fira-code')
    const fresh = await import('./fonts')
    expect(fresh.readSans()).toBe('theme')
    expect(fresh.readMono()).toBe('jetbrains-mono')
    expect(sansStack('geist' as never)).toBe('var(--font-sans)')
    expect(monoStack('fira-code' as never)).toContain('JetBrains Mono Variable')
    expect(() => applyFonts('geist' as never, 'fira-code' as never)).not.toThrow()
  })

  it('lazily initializes navTabs hiddenNavTabs when populated before module import', async () => {
    vi.resetModules()
    localStorage.setItem('poseidon.hiddenNavTabs', JSON.stringify(['inbox']))
    const navTabs = await import('./navTabs')
    expect(() => navTabs.setNavTabShown('inbox', true)).not.toThrow()
    expect(localStorage.getItem('poseidon.hiddenNavTabs')).toBe('[]')
  })

  it('supports tabLs storage, custom eq, remove(), and refresh()', () => {
    const listener = vi.fn()
    const s = persistedStore<{ a: number }>('test.tab', {
      storage: 'tabLs',
      parse: (raw) => (raw ? (JSON.parse(raw) as { a: number }) : { a: 0 }),
      serialize: JSON.stringify,
      eq: (x, y) => x.a === y.a,
    })
    s.subscribe(listener)

    expect(s.get()).toEqual({ a: 0 })
    s.set({ a: 0 })
    expect(listener).not.toHaveBeenCalled()

    s.set({ a: 7 })
    expect(listener).toHaveBeenCalledTimes(1)
    expect(sessionStorage.getItem(`${LS_PREFIX}test.tab`)).toBe('{"a":7}')
    expect(localStorage.getItem(`${LS_PREFIX}test.tab`)).toBe('{"a":7}')

    sessionStorage.setItem(`${LS_PREFIX}test.tab`, '{"a":9}')
    s.refresh()
    expect(s.get()).toEqual({ a: 9 })
    expect(listener).toHaveBeenCalledTimes(2)

    s.remove()
    expect(s.get()).toEqual({ a: 0 })
    expect(sessionStorage.getItem(`${LS_PREFIX}test.tab`)).toBeNull()
    expect(localStorage.getItem(`${LS_PREFIX}test.tab`)).toBeNull()
    expect(listener).toHaveBeenCalledTimes(3)
  })
})
