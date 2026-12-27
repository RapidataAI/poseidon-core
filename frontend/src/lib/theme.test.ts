import { afterEach, describe, expect, it, vi } from 'vitest'
import { allThemes, applyTheme, CORE_THEMES, readPref } from './theme'

vi.mock('@/modules/slots', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/modules/slots')>()
  const paper = {
    id: 'paper',
    themes: [
      { id: 'paper', label: 'Paper', swatch: '#fbf7ef', scheme: 'light' as const, default: true },
      { id: 'ink', label: 'Ink', swatch: '#141210', scheme: 'dark' as const },
    ],
  }
  // paper alone, so a compiled-in module's default themes don't decide what System resolves to.
  return { ...actual, themeContributions: () => actual.themeContributions([paper]) }
})

afterEach(() => localStorage.clear())

function html(attr: string) {
  return document.documentElement.getAttribute(attr)
}

describe('themes', () => {
  it('write the scheme beside the theme, so code never branches on a name', () => {
    applyTheme('github')
    expect([html('data-theme'), html('data-scheme')]).toEqual(['github', 'dark'])
    applyTheme('paper')
    expect([html('data-theme'), html('data-scheme')]).toEqual(['paper', 'light'])
  })

  it('offer a module theme after core\'s, every id once', () => {
    const ids = allThemes().map((t) => t.id)
    expect(ids.slice(0, CORE_THEMES.length)).toEqual(CORE_THEMES.map((t) => t.id))
    expect(ids).toContain('paper')
    expect(new Set([...ids, 'system']).size).toBe(ids.length + 1)
  })

  it('resolve System to a default module theme of the OS scheme, else core\'s', () => {
    for (const [dark, want] of [[false, 'paper'], [true, 'tide-dark']] as const) {
      vi.stubGlobal('matchMedia', (q: string) => ({ matches: dark && q.includes('dark'), addEventListener() {}, removeEventListener() {} }))
      applyTheme('system')
      expect(html('data-theme')).toBe(want)
    }
    vi.unstubAllGlobals()
  })

  it.each([
    ['paper', 'paper'],
    ['gone', 'system'],
    ['light', 'system'],
    ['dark', 'system'],
  ])('read a stored %s as %s: one no module offers reads as system', (stored, want) => {
    localStorage.setItem('poseidon.theme', stored)
    expect(readPref()).toBe(want)
  })
})
