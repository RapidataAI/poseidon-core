import { describe, expect, it } from 'vitest'
import { findSdkViolations, internalImports, renderTodo } from './boundary'

const SOURCES = {
  '/d/modules/a/web/index.tsx': `import { cn } from '@/lib/utils'\nimport { Button } from '@poseidon/dashboard/src/components/ui/button'\nimport { defineModule } from '@poseidon/dashboard/sdk'`,
  '/d/modules/a/web/a.test.tsx': `import { cn } from '@/lib/utils'`,
  '/d/modules/a/web/mock.ts': `import x from '@/api/types'`,
}

describe('sdk boundary', () => {
  it.each([
    ['an empty todo fails both internal imports', '', 0, 2],
    ['the rendered todo passes', renderTodo(SOURCES), 2, 0],
    ['a stale line fails', renderTodo(SOURCES) + '/d/gone.ts -> @/lib/utils\n', 3, 1],
    ['a todo grown past its pinned length fails', renderTodo(SOURCES), 1, 1],
  ])('%s', (_, todo, lines, n) => {
    expect(findSdkViolations(SOURCES, todo, lines)).toHaveLength(n)
  })

  it('skips tests and mocks and the sdk itself', () => {
    expect(internalImports(SOURCES)).toEqual([
      '/d/modules/a/web/index.tsx -> @/lib/utils',
      '/d/modules/a/web/index.tsx -> @poseidon/dashboard/src/components/ui/button',
    ])
  })
})
