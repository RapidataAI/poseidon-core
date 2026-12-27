import { useCallback, useEffect, useMemo, useState, type RefObject } from 'react'
import { useFonts } from '@/lib/fonts'
import { useTheme } from '@/lib/theme'
import { xtermTheme, type Palette } from './terminalScenes'

// The message kind vessel/poseidon-ttyd-bridge.js listens for inside ttyd's page.
const KIND = 'poseidon-term'

// Allowed ⌘ chords forwarded from ttyd (matches CORE_KEYMAP mod+ bindings).
const FORWARDED_KEYS: Record<string, string> = {
  k: 'KeyK',
  '.': 'Period',
  '\\': 'Backslash',
}

function resolveOrigin(src: string | undefined): string | undefined {
  if (!src) return undefined
  try {
    const origin = new URL(src, location.href).origin
    return origin !== 'null' ? origin : undefined
  } catch {
    return undefined
  }
}

function hex(value: string, fallback: string): string {
  const v = value.trim()
  if (/^#[0-9a-f]{6}$/i.test(v)) return v.toLowerCase()
  if (/^#[0-9a-f]{3}$/i.test(v)) return '#' + [...v.slice(1)].map((c) => c + c).join('').toLowerCase()
  const rgb = v.match(/^rgba?\(\s*(\d+)[\s,]+(\d+)[\s,]+(\d+)/i)
  return rgb ? '#' + rgb.slice(1, 4).map((n) => (+n).toString(16).padStart(2, '0')).join('') : fallback
}

function mix(a: string, b: string, t: number): string {
  const ch = (h: string, i: number) => parseInt(h.slice(1 + 2 * i, 3 + 2 * i), 16)
  return '#' + [0, 1, 2].map((i) => Math.round(ch(a, i) + (ch(b, i) - ch(a, i)) * t).toString(16).padStart(2, '0')).join('')
}

// dashboardTermTheme is the xterm theme the dashboard's current theme implies, opaque on --surface-app.
export function dashboardTermTheme() {
  const css = getComputedStyle(document.documentElement)
  const tok = (name: string, fallback: string) => hex(css.getPropertyValue(name), fallback)
  const base = tok('--surface-app', '#060b16')
  const focus = tok('--border-focus', '#2b8fff')
  const green = tok('--status-running', '#0a9d86')
  const red = tok('--status-failed', '#d8474d')
  const p: Palette = {
    base,
    text: tok('--text-strong', '#f1f1f1'),
    accent: tok('--agent-orange', '#d97a45'),
    shimmer: tok('--status-pending', '#bd7e0a'),
    link: tok('--brand', '#007efb'),
    red,
    green,
    yellow: tok('--status-pending', '#bd7e0a'),
    blue: tok('--brand', '#007efb'),
    magenta: tok('--status-merged', '#7c5cff'),
    cyan: tok('--accent-cyan', '#0aa6b0'),
    brightBlack: tok('--text-faint', '#6b6e76'),
    white: tok('--text-body', '#c5c8cf'),
    diff: { added: mix(base, green, 0.16), removed: mix(base, red, 0.16), addedWord: mix(base, green, 0.34), removedWord: mix(base, red, 0.34) },
  }
  return { ...xtermTheme(p), background: base, cursor: focus, selectionBackground: mix(base, focus, 0.3) }
}

function monoFont(): string {
  return getComputedStyle(document.documentElement).getPropertyValue('--font-mono').trim() || 'monospace'
}

// themedHref carries the first paint's theme and font in ttyd's query, so the frame never flashes black.
// Canvas, not WebGL: on some GPUs WebGL's glyph texture paints red and blue swapped until the theme is set again.
export function themedHref(href: string): string {
  const q = new URLSearchParams({
    rendererType: 'canvas',
    theme: JSON.stringify(dashboardTermTheme()),
    fontFamily: monoFont(),
    disableResizeOverlay: 'true',
  })
  return href + (href.includes('?') ? '&' : '?') + q
}

// useTermBridge is the dashboard's side of vessel/poseidon-ttyd-bridge.js. A vessel on a platform
// without it never answers, so `ready` stays false and the frame stays a plain click-to-type one.
export function useTermBridge(frameRef: RefObject<HTMLIFrameElement | null>, src: string | undefined, themed: boolean) {
  const [readySrc, setReadySrc] = useState<string>()
  const [focused, setFocused] = useState(false)
  const ready = !!src && readySrc === src
  const { theme } = useTheme()
  const { mono } = useFonts()

  const expectedOrigin = useMemo(() => resolveOrigin(src), [src])

  const send = useCallback(
    (msg: Record<string, unknown>) => {
      const w = frameRef.current?.contentWindow
      if (w && expectedOrigin) w.postMessage({ kind: KIND, ...msg }, expectedOrigin)
    },
    [frameRef, expectedOrigin],
  )

  useEffect(() => {
    if (!src || !expectedOrigin) return
    let heard = false
    const onMessage = (e: MessageEvent) => {
      const m = e.data
      if (!m || m.kind !== KIND || e.origin !== expectedOrigin || e.source !== frameRef.current?.contentWindow) return
      if (m.op === 'ready') {
        heard = true
        setReadySrc(src)
      }
      if (m.op === 'focus') setFocused(!!m.focused)
      if (m.op === 'key' && typeof m.key === 'string' && !m.shift && !m.alt) {
        const key = m.key.toLowerCase()
        const code = FORWARDED_KEYS[key]
        if (code) window.dispatchEvent(new KeyboardEvent('keydown', { key, code, metaKey: true }))
      }
    }
    window.addEventListener('message', onMessage)
    const greet = () => heard || send({ op: 'hello' })
    const frame = frameRef.current
    frame?.addEventListener('load', greet)
    const hello = window.setInterval(() => (heard ? window.clearInterval(hello) : greet()), 500)
    return () => {
      window.removeEventListener('message', onMessage)
      frame?.removeEventListener('load', greet)
      window.clearInterval(hello)
    }
  }, [src, expectedOrigin, send, frameRef])

  useEffect(() => {
    if (ready && themed) send({ op: 'style', theme: dashboardTermTheme(), fontFamily: monoFont() })
  }, [ready, themed, theme, mono, send])

  const focus = useCallback(() => {
    frameRef.current?.focus()
    send({ op: 'focus' })
  }, [frameRef, send])

  return { ready, focused: ready && focused, focus }
}
