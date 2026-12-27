import { describe, expect, it } from 'vitest'
import { CORE_MODULES, findBoundaryViolations, keyByRepoPath, resolve, specifier, SPECIFIER } from '@/test/boundaries'

const HERE = '/frontend/src/modules/boundaries.test.ts'
const SOURCES = keyByRepoPath(HERE, import.meta.glob('/src/**/*.{ts,tsx}', { query: '?raw', import: 'default', eager: true }))
// The mock gateway and Storybook sit outside src but ship module data: wire types and mock routes only.
const OUTSIDE = keyByRepoPath(HERE, import.meta.glob(['/mock/**/*.{ts,tsx}', '/.storybook/**/*.{ts,tsx}'], { query: '?raw', import: 'default', eager: true }))

describe('module boundaries', () => {
  it('reads the sources', () => {
    expect(Object.keys(SOURCES)).toContain('/frontend/src/modules/registry.ts')
    expect(Object.keys(SOURCES)).toContain('/frontend/src/modules/core.ts')
    expect(Object.keys(SOURCES).some((f) => f.startsWith('/frontend/src/modules/dump/'))).toBe(true)
    expect(Object.keys(OUTSIDE)).toContain('/frontend/mock/data.ts')
    expect(Object.keys(OUTSIDE)).toContain('/frontend/.storybook/preview.tsx')
  })

  it('keeps core and modules apart', () => {
    expect(findBoundaryViolations(SOURCES, OUTSIDE, [CORE_MODULES])).toEqual([])
  })

  it('catches a core import of a module and a module importing another', () => {
    expect(resolve('/frontend/src/lib/navTabs.ts', '@/modules/sketches/api')).toBe('/frontend/src/modules/sketches/api')
    expect(
      findBoundaryViolations(
        {
          '/frontend/src/lib/x.ts': `import '@/modules/sketches/api'`,
          '/frontend/src/lib/idx.ts': `import '@/modules/sketches'`,
          '/frontend/src/modules/a/x.ts': `import '../b/y'`,
          '/frontend/src/modules/a/idx.ts': `import '../b'`,
          '/frontend/src/modules/a/canon.ts': `import '@/modules/a/../b/api'`,
          '/frontend/src/modules/a/pkg.ts': `import '@poseidon/dashboard/src/modules/b/api'`,
        },
        { '/frontend/mock/data.ts': `import '../src/modules/scratch/api'` },
        [CORE_MODULES],
      ),
    ).toHaveLength(7)
    expect(resolve('/frontend/mock/data.ts', '../src/modules/scratch/types')).toBe('/frontend/src/modules/scratch/types')
    expect([...`vi.mock('@/modules/scratch/api', () => ({}))`.matchAll(SPECIFIER)].map(specifier)).toEqual(['@/modules/scratch/api'])
    const augments = "declare module '@/api/types' {}"
    const deployment = /^\/deployment\/modules\/([^/]+)\/web\//
    expect(
      findBoundaryViolations({ '/frontend/src/modules/a/types.ts': augments, '/deployment/modules/b/web/types.ts': augments }, {}, [CORE_MODULES, deployment]),
    ).toEqual([`/frontend/src/modules/a/types.ts augments '@/api/types'; the mock compiles it without the @/ alias, so use a relative path`])
  })
})
