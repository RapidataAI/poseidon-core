import { useCallback, useSyncExternalStore } from 'react'
import { TERMINAL_SCENES } from '@/components/chat/terminalScenes'
import { themeContributions } from '@/modules/slots'
// Core's theme blocks load with the themes, so a page that draws no layout (a story) still has them.
import '@/layouts/tide/tide.css'
import '@/layouts/tide/glass.css'

// Code branches on a theme's scheme, never its name: a module may add themes (docs/design/themes-and-layouts.md).
export type ThemeScheme = 'light' | 'dark'
// 'system' or a theme id.
export type ThemePref = string

export interface Theme {
  // The [data-theme] value and the stored choice: never rename one.
  id: string
  label: string
  // The picker chip's CSS background.
  swatch: string
  scheme: ThemeScheme
  // System resolves to the first enabled default theme of the OS's scheme, else core's Tide pair.
  default?: boolean
  // The layout id this theme brings, for a look that needs structure too: it renders while the theme is
  // on, over the reader's own choice, and Settings › Look leaves it out.
  layout?: string
}

export const CORE_THEMES: ReadonlyArray<Theme> = [
  { id: 'tide-light', label: 'Tide Paper', swatch: '#f7f4ee', scheme: 'light', default: true },
  { id: 'tide-dark', label: 'Tide Charcoal', swatch: '#141210', scheme: 'dark', default: true },
  { id: 'linear', label: 'Indigo', swatch: '#5e6ad2', scheme: 'dark' },
  { id: 'github', label: 'Midnight', swatch: '#0d1117', scheme: 'dark' },
  { id: 'tokyo-night', label: 'Tokyo Night', swatch: '#1a1b26', scheme: 'dark' },
  { id: 'catppuccin-mocha', label: 'Catppuccin Mocha', swatch: 'linear-gradient(135deg, #1e1e2e 55%, #cba6f7 100%)', scheme: 'dark' },
  { id: 'engraving-light', label: 'Engraving Paper', swatch: 'linear-gradient(135deg, #fff7e9 60%, #a42e0e 100%)', scheme: 'light' },
  { id: 'engraving-dark', label: 'Engraving Night', swatch: 'linear-gradient(135deg, #082738 60%, #ff9268 100%)', scheme: 'dark' },
  { id: 'research-paper', label: 'Research Paper', swatch: 'linear-gradient(135deg, #ffffff 60%, #1a1a1a 100%)', scheme: 'light' },
  { id: 'matrix', label: 'Matrix', swatch: 'linear-gradient(135deg, #030503 0%, #00331a 55%, #00ff66 100%)', scheme: 'dark' },
  { id: 'glass', label: 'Glass', swatch: `center / cover url(${TERMINAL_SCENES[0].wallpaper})`, scheme: 'dark', layout: 'glass' },
]

// The System chip, split between the two themes System resolves to; a default theme's swatch is a colour.
export function systemSwatch(): string {
  return `linear-gradient(135deg, ${defaultTheme('light').swatch} 50%, ${defaultTheme('dark').swatch} 50%)`
}

// What System shows for a scheme: an enabled module's default theme, else core's Tide half.
function defaultTheme(scheme: ThemeScheme): Theme {
  return [...themeContributions(), ...CORE_THEMES].find((t) => t.default && t.scheme === scheme)!
}

// Core's themes, then the enabled modules'.
export function allThemes(): Theme[] {
  return [...CORE_THEMES, ...themeContributions()]
}

const KEY = 'poseidon.theme'

function systemDark(): boolean {
  return window.matchMedia('(prefers-color-scheme: dark)').matches
}

// A stored theme no enabled module offers reads as 'system' and stays stored for its return.
export function readPref(): ThemePref {
  const v = localStorage.getItem(KEY)
  return v !== null && allThemes().some((t) => t.id === v) ? v : 'system'
}

// flippedTheme is where a one-click light/dark switch lands: what System shows for the other scheme.
export function flippedTheme(scheme: ThemeScheme): string {
  return defaultTheme(scheme === 'dark' ? 'light' : 'dark').id
}

function resolve(pref: ThemePref): Theme {
  if (pref === 'system') return defaultTheme(systemDark() ? 'dark' : 'light')
  return allThemes().find((t) => t.id === pref) ?? defaultTheme('light')
}

let applied: Theme | undefined
const appliedListeners = new Set<() => void>()

// applyTheme writes the resolved theme and its scheme onto <html>. Called on load (before
// React mounts, see main.tsx) and whenever the preference changes.
export function applyTheme(pref: ThemePref = readPref()) {
  const theme = resolve(pref)
  document.documentElement.setAttribute('data-theme', theme.id)
  document.documentElement.setAttribute('data-scheme', theme.scheme)
  applied = theme
  appliedListeners.forEach((l) => l())
}

function subscribeApplied(cb: () => void): () => void {
  appliedListeners.add(cb)
  return () => {
    appliedListeners.delete(cb)
  }
}

// The layout id the theme on <html> brings. Not useTheme(): every page renders a layout, and jsdom
// lacks the matchMedia it subscribes to.
export function useBroughtLayout(): string | undefined {
  return useSyncExternalStore(subscribeApplied, () => applied?.layout)
}

const listeners = new Set<() => void>()
function emit() {
  listeners.forEach((l) => l())
}

function subscribe(cb: () => void): () => void {
  listeners.add(cb)
  const mql = window.matchMedia('(prefers-color-scheme: dark)')
  const onSystem = () => {
    if (readPref() === 'system') applyTheme('system')
    cb()
  }
  mql.addEventListener('change', onSystem)
  return () => {
    listeners.delete(cb)
    mql.removeEventListener('change', onSystem)
  }
}

export function useTheme() {
  const preference = useSyncExternalStore(
    subscribe,
    readPref,
    () => 'system' as const,
  )
  const setTheme = useCallback((next: ThemePref) => {
    localStorage.setItem(KEY, next)
    applyTheme(next)
    emit()
  }, [])
  const { id, scheme } = resolve(preference)
  return { preference, theme: id, scheme, setTheme }
}
