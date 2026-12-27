import { choicePref } from '@/lib/choicePref'
import dusk from './wallpapers/dusk.svg'
import ember from './wallpapers/ember.svg'
import night from './wallpapers/night.svg'

// A terminal scene sets the browser terminal into a desktop: a wallpaper, a frosted window and an
// xterm theme with a clear background, so the wallpaper shows through the text.

export interface Palette {
  base: string
  text: string
  accent: string
  shimmer: string
  link: string
  red: string
  green: string
  yellow: string
  blue: string
  magenta: string
  cyan: string
  brightBlack: string
  white: string
  // Diff rows, line then changed words, translucent over the glass.
  diff: { added: string; removed: string; addedWord: string; removedWord: string }
}

export interface TerminalScene {
  id: string
  label: string
  paletteName: string
  wallpaper: string
  glass: string
  dots: [string, string, string]
  palette: Palette
}

export const TERMINAL_SCENES: TerminalScene[] = [
  {
    id: 'night',
    label: 'Night',
    paletteName: 'Catppuccin',
    wallpaper: night,
    glass: 'rgba(17, 17, 27, 0.58)',
    dots: ['#f38ba8', '#f9e2af', '#a6e3a1'],
    palette: {
      base: '#11111b',
      text: '#cdd6f4',
      accent: '#fab387',
      shimmer: '#f9e2af',
      link: '#b4befe',
      red: '#f38ba8',
      green: '#a6e3a1',
      yellow: '#f9e2af',
      blue: '#89b4fa',
      magenta: '#f5c2e7',
      cyan: '#94e2d5',
      brightBlack: '#585b70',
      white: '#bac2de',
      diff: { added: '#2e5040b3', removed: '#5a3048b3', addedWord: '#3f6e55d9', removedWord: '#7a4062d9' },
    },
  },
  {
    id: 'dusk',
    label: 'Dusk',
    paletteName: 'Rosé Pine',
    wallpaper: dusk,
    glass: 'rgba(25, 23, 36, 0.6)',
    dots: ['#eb6f92', '#f6c177', '#9ccfd8'],
    palette: {
      base: '#191724',
      text: '#e0def4',
      accent: '#ebbcba',
      shimmer: '#f6c177',
      link: '#9ccfd8',
      red: '#eb6f92',
      green: '#a3d9b1',
      yellow: '#f6c177',
      blue: '#9ccfd8',
      magenta: '#c4a7e7',
      cyan: '#ebbcba',
      brightBlack: '#6e6a86',
      white: '#e0def4',
      diff: { added: '#2f6f5ab3', removed: '#7a2e4ab3', addedWord: '#3f8f73d9', removedWord: '#9c3a5cd9' },
    },
  },
  {
    id: 'ember',
    label: 'Ember',
    paletteName: 'Gruvbox',
    wallpaper: ember,
    glass: 'rgba(36, 26, 22, 0.62)',
    dots: ['#fb4934', '#fabd2f', '#b8bb26'],
    palette: {
      base: '#1d1715',
      text: '#ebdbb2',
      accent: '#fe8019',
      shimmer: '#fabd2f',
      link: '#83a598',
      red: '#fb4934',
      green: '#b8bb26',
      yellow: '#fabd2f',
      blue: '#83a598',
      magenta: '#d3869b',
      cyan: '#8ec07c',
      brightBlack: '#928374',
      white: '#d5c4a1',
      diff: { added: '#3a4a1ec0', removed: '#5e2420c0', addedWord: '#56682ad9', removedWord: '#80302bd9' },
    },
  },
]

function mix(a: string, b: string, t: number): string {
  const ch = (hex: string, i: number) => parseInt(hex.slice(1 + 2 * i, 3 + 2 * i), 16)
  return '#' + [0, 1, 2].map((i) => Math.round(ch(a, i) + (ch(b, i) - ch(a, i)) * t).toString(16).padStart(2, '0')).join('')
}

// A harness's TUI reaches the browser through tmux as 256-colour codes, so its text, greys, accents and
// diff rows are recoloured here; a null slot keeps xterm's default.
function extendedAnsi(p: Palette): (string | null)[] {
  const slots: (string | null)[] = Array(240).fill(null)
  const set = (n: number, color: string) => (slots[n - 16] = color)
  for (let i = 0; i < 24; i++) set(232 + i, mix(p.base, p.text, (i + 1) / 25))
  for (const [n, t] of [[59, 0.3], [102, 0.52], [145, 0.7], [188, 0.86]] as const) set(n, mix(p.base, p.text, t))
  set(16, p.base)
  set(231, p.text)
  set(174, p.accent)
  set(216, p.shimmer)
  set(180, p.shimmer)
  set(153, p.link)
  set(211, p.red)
  set(220, p.yellow)
  set(114, p.green)
  set(77, p.green)
  set(167, p.red)
  set(73, p.cyan)
  set(74, p.blue)
  set(22, p.diff.added)
  set(28, p.diff.addedWord)
  set(52, p.diff.removed)
  set(88, p.diff.removedWord)
  set(148, p.cyan)
  set(186, p.yellow)
  set(197, p.red)
  set(141, p.magenta)
  set(81, p.blue)
  set(208, p.accent)
  return slots
}

export function xtermTheme(p: Palette) {
  return {
    background: '#00000000',
    foreground: p.text,
    cursor: p.accent,
    cursorAccent: p.base,
    selectionBackground: p.text + '33',
    black: p.base,
    red: p.red,
    green: p.green,
    yellow: p.yellow,
    blue: p.blue,
    magenta: p.magenta,
    cyan: p.cyan,
    white: p.white,
    brightBlack: p.brightBlack,
    brightRed: p.red,
    brightGreen: p.green,
    brightYellow: p.yellow,
    brightBlue: p.blue,
    brightMagenta: p.magenta,
    brightCyan: p.cyan,
    brightWhite: p.text,
    extendedAnsi: extendedAnsi(p),
  }
}

let scrollbar: number | undefined

// scrollbarWidth is how wide this browser draws a classic scrollbar, 0 where they overlay. xterm
// leaves that room for its own, so a frame that much wider, clipped, hides a bar tmux never scrolls.
export function scrollbarWidth(): number {
  if (scrollbar === undefined) {
    const probe = document.createElement('div')
    probe.style.cssText = 'position:absolute;top:-200px;width:100px;height:100px;overflow:scroll'
    document.body.appendChild(probe)
    scrollbar = probe.offsetWidth - probe.clientWidth
    probe.remove()
  }
  return scrollbar
}

// sceneHref passes the scene to ttyd as client options in the query, which it reads over the
// options the vessel started it with.
export function sceneHref(href: string, scene: TerminalScene): string {
  const options = new URLSearchParams({
    rendererType: 'canvas',
    allowTransparency: 'true',
    theme: JSON.stringify(xtermTheme(scene.palette)),
  })
  return href + (href.includes('?') ? '&' : '?') + options
}

export const CLASSIC_TERMINAL = 'classic'

export const terminalScenePref = choicePref('terminalScene', CLASSIC_TERMINAL, [
  CLASSIC_TERMINAL,
  ...TERMINAL_SCENES.map((s) => s.id),
])

// useTerminalScene is the scene picked on this device, undefined for the classic terminal.
export function useTerminalScene(): TerminalScene | undefined {
  const id = terminalScenePref.use()
  return TERMINAL_SCENES.find((s) => s.id === id)
}
