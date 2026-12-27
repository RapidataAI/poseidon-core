/// <reference types="node" />
import { readFileSync } from 'node:fs'
import '@/modules/install'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { allThemes } from './theme'

// The CSS contract between themes and layouts (docs/design/themes-and-layouts.md), read from source.
// From disk: vitest's css: false empties even a ?raw stylesheet import.
const ROOT = fileURLToPath(import.meta.url).replace(/\/src\/lib\/[^/]+$/, '')
const CSS = Object.fromEntries(Object.keys(import.meta.glob('/src/**/*.css')).map((file) => [file, readFileSync(ROOT + file, 'utf8')]))
const CODE = import.meta.glob('/src/**/*.{ts,tsx}', { query: '?raw', import: 'default', eager: true }) as Record<string, string>

interface Rule {
  file: string
  selector: string
  props: string[]
}

// Innermost blocks only: a rule inside @media keeps its own selector.
function rules(): Rule[] {
  const out: Rule[] = []
  for (const [file, text] of Object.entries(CSS)) {
    const css = text.replace(/\/\*[\s\S]*?\*\//g, '')
    for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      const selector = m[1].split(';').pop()!.trim()
      const props = m[2].split(';').map((d) => d.split(':')[0].trim()).filter(Boolean)
      out.push({ file, selector, props })
    }
  }
  return out
}

const THEME_RULE = /^\[data-theme="([^"]+)"\]$/
const ALL = rules()
const themeRules = (id: string) => ALL.filter((r) => r.selector === `[data-theme="${id}"]`)
const PALETTE = themeRules('tide-dark').flatMap((r) => r.props).filter((p) => p.startsWith('--') && p !== '--radius')

describe('the theme contract', () => {
  it('has a palette to check against', () => {
    expect(PALETTE).toEqual(expect.arrayContaining(['--surface-app', '--brand', '--text-body', '--status-failed']))
  })

  it('has every theme set the whole palette', () => {
    const missing = allThemes().flatMap(({ id }) => {
      const set = new Set(themeRules(id).flatMap((r) => r.props))
      return PALETTE.filter((p) => !set.has(p)).map((p) => `${id}: ${p}`)
    })
    expect(missing, 'a token a theme leaves out falls through to the light :root value').toEqual([])
  })

  it('keeps the light palette in a layer, so a theme block wins wherever its CSS is bundled', () => {
    const css = CSS['/src/index.css'].replace(/\/\*[\s\S]*?\*\//g, '')
    expect(css).toMatch(/@layer base\s*\{\s*:root\s*\{\s*color-scheme:\s*light;/)
  })

  it('keeps a theme block to custom properties', () => {
    const extra = ALL.filter((r) => THEME_RULE.test(r.selector)).flatMap((r) =>
      r.props.filter((p) => !p.startsWith('--') && p !== 'color-scheme').map((p) => `${r.file} ${r.selector}: ${p}`),
    )
    expect(extra, 'a theme sets values; sizing, spacing and position are a layout\'s').toEqual([])
  })

  it('selects on a theme name only in that theme\'s own block', () => {
    const coupled = ALL.filter((r) => r.selector.includes('data-theme') && !THEME_RULE.test(r.selector))
    expect(coupled.map((r) => `${r.file}: ${r.selector}`), 'select [data-scheme="dark"] or use dark: instead').toEqual([])
  })

  it('leaves branching on a theme name to lib/theme', () => {
    const coupled = Object.entries(CODE)
      .filter(([file]) => !file.endsWith('/lib/theme.ts') && !/\.test\.tsx?$/.test(file))
      .filter(([, text]) => /['"`]\[?data-theme|\btheme\s*[!=]==/.test(text))
      .map(([file]) => file)
    expect(coupled, 'read useTheme().scheme instead').toEqual([])
  })
})
