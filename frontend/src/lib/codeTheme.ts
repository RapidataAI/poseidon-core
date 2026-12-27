import { useCallback } from 'react'
import { persistedStore } from '@/lib/storage'

// The nine syntax slots index.css paints highlight.js tokens with (--hl-*).
export interface CodePalette {
  base: string
  comment: string
  keyword: string
  string: string
  number: string
  type: string
  func: string
  attr: string
  meta: string
}

export interface CodeTheme {
  value: string
  label: string
  // A theme without one side leaves that scheme on the app theme's own palette.
  light?: CodePalette
  dark?: CodePalette
}

const p = (base: string, comment: string, keyword: string, string: string, number: string, type: string, func: string, attr: string, meta: string): CodePalette => ({
  base,
  comment,
  keyword,
  string,
  number,
  type,
  func,
  attr,
  meta,
})

export const CODE_THEMES: ReadonlyArray<CodeTheme> = [
  { value: 'auto', label: 'Match the app theme' },
  {
    value: 'vscode',
    label: 'VS Code',
    light: p('#24292f', '#0a7d3f', '#0f52d9', '#a31515', '#098658', '#1f7f99', '#7a5c14', '#001f9e', '#a01fb5'),
    dark: p('#d4d4d4', '#6a9955', '#569cd6', '#ce9178', '#b5cea8', '#4ec9b0', '#dcdcaa', '#9cdcfe', '#c586c0'),
  },
  {
    value: 'github',
    label: 'GitHub',
    light: p('#24292f', '#6e7781', '#cf222e', '#0a3069', '#0550ae', '#953800', '#8250df', '#0550ae', '#116329'),
    dark: p('#e6edf3', '#8b949e', '#ff7b72', '#a5d6ff', '#79c0ff', '#ffa657', '#d2a8ff', '#79c0ff', '#7ee787'),
  },
  {
    value: 'one',
    label: 'One Dark / Light',
    light: p('#383a42', '#a0a1a7', '#a626a4', '#50a14f', '#986801', '#c18401', '#4078f2', '#e45649', '#0184bc'),
    dark: p('#abb2bf', '#7f848e', '#c678dd', '#98c379', '#d19a66', '#e5c07b', '#61afef', '#e06c75', '#56b6c2'),
  },
  {
    value: 'dracula',
    label: 'Dracula',
    light: p('#1f1f1f', '#635d97', '#a3144d', '#846e15', '#644ac9', '#036a96', '#14710a', '#a34d14', '#a3144d'),
    dark: p('#f8f8f2', '#6272a4', '#ff79c6', '#f1fa8c', '#bd93f9', '#8be9fd', '#50fa7b', '#ffb86c', '#ff79c6'),
  },
  {
    value: 'monokai',
    label: 'Monokai',
    dark: p('#f8f8f2', '#88846f', '#f92672', '#e6db74', '#ae81ff', '#66d9ef', '#a6e22e', '#fd971f', '#f92672'),
  },
  {
    value: 'nord',
    label: 'Nord',
    light: p('#2e3440', '#7b88a1', '#5e81ac', '#4f894c', '#97365b', '#398eac', '#3b6ea8', '#2e3440', '#5e81ac'),
    dark: p('#d8dee9', '#7b88a1', '#81a1c1', '#a3be8c', '#b48ead', '#8fbcbb', '#88c0d0', '#d8dee9', '#5e81ac'),
  },
  {
    value: 'solarized',
    label: 'Solarized',
    light: p('#586e75', '#93a1a1', '#859900', '#2aa198', '#d33682', '#b58900', '#268bd2', '#cb4b16', '#6c71c4'),
    dark: p('#93a1a1', '#657b83', '#859900', '#2aa198', '#d33682', '#b58900', '#268bd2', '#cb4b16', '#6c71c4'),
  },
  {
    value: 'tokyo-night',
    label: 'Tokyo Night',
    light: p('#3760bf', '#848cb5', '#9854f1', '#587539', '#b15c00', '#007197', '#2e7de9', '#387068', '#006a83'),
    dark: p('#c0caf5', '#565f89', '#bb9af7', '#9ece6a', '#ff9e64', '#2ac3de', '#7aa2f7', '#73daca', '#7dcfff'),
  },
  {
    value: 'catppuccin',
    label: 'Catppuccin',
    light: p('#4c4f69', '#8c8fa1', '#8839ef', '#40a02b', '#fe640b', '#df8e1d', '#1e66f5', '#e64553', '#ea76cb'),
    dark: p('#cdd6f4', '#9399b2', '#cba6f7', '#a6e3a1', '#fab387', '#f9e2af', '#89b4fa', '#eba0ac', '#f5c2e7'),
  },
  {
    value: 'gruvbox',
    label: 'Gruvbox',
    light: p('#3c3836', '#928374', '#9d0006', '#79740e', '#8f3f71', '#b57614', '#427b58', '#076678', '#af3a03'),
    dark: p('#ebdbb2', '#928374', '#fb4934', '#b8bb26', '#d3869b', '#fabd2f', '#8ec07c', '#83a598', '#fe8019'),
  },
  {
    value: 'pierre',
    label: 'Pierre (t3)',
    light: p('#0a0a0a', '#737373', '#d32a61', '#199f43', '#1ca1c7', '#a631be', '#693acf', '#d47628', '#1a85d4'),
    dark: p('#fafafa', '#737373', '#ff678d', '#5ecc71', '#68cdf2', '#d568ea', '#9d6afb', '#ffa359', '#69b1ff'),
  },
]

export const DEFAULT_CODE_THEME = 'auto'
const STYLE_ID = 'poseidon-code-theme'

const parseCodeTheme = (v: string | null) =>
  CODE_THEMES.some((t) => t.value === v) ? (v as string) : DEFAULT_CODE_THEME

const codeThemeStore = persistedStore<string>('codeTheme', {
  parse: parseCodeTheme,
  serialize: (v) => v,
  serverSnapshot: () => DEFAULT_CODE_THEME,
})

export function readCodeTheme(): string {
  return codeThemeStore.get()
}

const vars = (pal: CodePalette) =>
  Object.entries(pal)
    .map(([slot, color]) => `--hl-${slot}: ${color};`)
    .join(' ')

// applyCodeTheme writes the chosen palette as one style element, keyed on data-scheme so a light
// or dark app theme picks its side; :root[…] outranks the per-theme [data-theme] blocks in index.css.
export function applyCodeTheme(value: string = readCodeTheme()) {
  const theme = CODE_THEMES.find((t) => t.value === value)
  document.getElementById(STYLE_ID)?.remove()
  if (!theme || (!theme.light && !theme.dark)) return
  const style = document.createElement('style')
  style.id = STYLE_ID
  style.textContent = [
    theme.light && `:root[data-scheme="light"] { ${vars(theme.light)} }`,
    theme.dark && `:root[data-scheme="dark"] { ${vars(theme.dark)} }`,
  ]
    .filter(Boolean)
    .join('\n')
  document.head.appendChild(style)
}

export function useCodeTheme() {
  const value = codeThemeStore.use()
  const set = useCallback((next: string) => {
    codeThemeStore.set(parseCodeTheme(next))
    applyCodeTheme(next)
  }, [])
  return { value, set }
}
