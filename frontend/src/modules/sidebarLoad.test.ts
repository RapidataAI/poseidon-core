import { describe, expect, it, vi } from 'vitest'

// A module registers its sidebar moves while it loads, and modules load inside api/hooks' own
// evaluation (api/hooks -> lib/sessions -> slots -> registry -> module). What it imports for that
// must not read api/hooks back, or the dashboard dies on a binding used before it exists.
vi.mock('@/modules/registry', async () => {
  const { registerSidebarMove } = await import('@/lib/sidebarMoves')
  await import('@/lib/sidebarFold')
  await import('@/lib/sidebarView')
  registerSidebarMove('alpha.later', 'later')
  return { MODULES: [], enabledModules: () => [], disabledModules: () => [] }
})

describe('a module that registers sidebar moves', () => {
  it('loads when api/hooks is the first file imported', async () => {
    await expect(import('@/api/hooks')).resolves.toBeDefined()
    const { sidebarMoveOf } = await import('@/lib/sidebarMoves')
    expect([sidebarMoveOf('alpha.later'), sidebarMoveOf('chat.done')]).toEqual(['later', 'done'])
  })
})
