import { describe, expect, it } from 'vitest'

// api/hooks reaches the slots through lib/sessions, and the slots reach api/hooks back
// through the modules. Loading from either end must not read a binding early.
describe('module slots', () => {
  it('load when api/hooks is the first file imported', async () => {
    await expect(import('@/api/hooks')).resolves.toBeDefined()
    await import('@/modules/install')
    const { contributors } = await import('@/modules/slots')
    expect(contributors().map((c) => c.id)).toEqual(expect.arrayContaining(['dump', 'splits', 'memory', 'transcripts']))
  })
})
