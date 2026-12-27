import { readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, expect, it } from 'vitest'

// The bundle emits CSS in import order, so an app file imported in main.tsx before index.css
// puts its CSS (a module theme) ahead of the palette and the theme reads wrong.
describe('main.tsx', () => {
  it('imports index.css before any app file', () => {
    const src = readFileSync(path.join(__dirname, 'main.tsx'), 'utf8')
    const imports = [...src.matchAll(/^import\s+(?:[^'"]*?\s+from\s+)?['"]([^'"]+)['"]/gm)].map((m) => m[1])
    const css = imports.indexOf('./index.css')
    expect(css).toBeGreaterThan(-1)
    expect(imports.slice(0, css).filter((p) => p.startsWith('@/') || p.startsWith('.'))).toEqual([])
  })
})
