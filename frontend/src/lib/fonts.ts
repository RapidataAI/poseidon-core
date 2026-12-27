import { useCallback } from 'react'
import { persistedStore } from '@/lib/storage'

export type SansFont = 'theme' | 'system' | 'inter'
export type MonoFont = 'jetbrains-mono' | 'system'

type Option<T> = { value: T; label: string; stack: string }

// 'theme' sets no choice, so each theme's own --font-sans stack applies.
export const SANS_OPTIONS: ReadonlyArray<Option<SansFont>> = [
  { value: 'theme', label: 'Theme default', stack: 'var(--font-sans)' },
  { value: 'system', label: 'System', stack: "system-ui, -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif" },
  { value: 'inter', label: 'Inter', stack: "'Inter Variable', system-ui, sans-serif" },
]

export const MONO_OPTIONS: ReadonlyArray<Option<MonoFont>> = [
  { value: 'jetbrains-mono', label: 'JetBrains Mono', stack: "'JetBrains Mono Variable', ui-monospace, SFMono-Regular, Menlo, monospace" },
  { value: 'system', label: 'System', stack: "ui-monospace, SFMono-Regular, 'SF Mono', Consolas, Menlo, monospace" },
]

export const DEFAULT_SANS: SansFont = 'theme'
export const DEFAULT_MONO: MonoFont = 'jetbrains-mono'

const parseFont =
  <T extends string>(options: ReadonlyArray<Option<T>>, fallback: T) =>
  (raw: string | null | undefined): T =>
    options.some((o) => o.value === raw) ? (raw as T) : fallback

const parseSans = parseFont(SANS_OPTIONS, DEFAULT_SANS)
const parseMono = parseFont(MONO_OPTIONS, DEFAULT_MONO)

const sansStore = persistedStore<SansFont>('font.sans', {
  parse: parseSans,
  serialize: (v) => v,
  serverSnapshot: () => DEFAULT_SANS,
})

const monoStore = persistedStore<MonoFont>('font.mono', {
  parse: parseMono,
  serialize: (v) => v,
  serverSnapshot: () => DEFAULT_MONO,
})

export function readSans(): SansFont {
  return sansStore.get()
}

export function readMono(): MonoFont {
  return monoStore.get()
}

export function sansStack(value: SansFont): string {
  const normalized = parseSans(value)
  return (SANS_OPTIONS.find((o) => o.value === normalized) ?? SANS_OPTIONS[0]).stack
}

export function monoStack(value: MonoFont): string {
  const normalized = parseMono(value)
  return (MONO_OPTIONS.find((o) => o.value === normalized) ?? MONO_OPTIONS[0]).stack
}

// Writes `--font-*-choice` fallback vars; never overwrites `--font-sans` so themes like Matrix win.
export function applyFonts(sans: SansFont = readSans(), mono: MonoFont = readMono()) {
  const root = document.documentElement
  const nextSans = parseSans(sans)
  const nextMono = parseMono(mono)
  if (nextSans === 'theme') root.style.removeProperty('--font-sans-choice')
  else root.style.setProperty('--font-sans-choice', sansStack(nextSans))
  root.style.setProperty('--font-mono-choice', monoStack(nextMono))
}

export function useFonts() {
  const sans = sansStore.use()
  const mono = monoStore.use()
  const setSans = useCallback((next: SansFont) => {
    sansStore.set(next)
    applyFonts(next, readMono())
  }, [])
  const setMono = useCallback((next: MonoFont) => {
    monoStore.set(next)
    applyFonts(readSans(), next)
  }, [])
  return { sans, mono, setSans, setMono }
}
