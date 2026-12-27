import { expect, it, vi } from 'vitest'

// A module imports the sdk while the module list is still loading, so the sdk must never load that list.
vi.mock('virtual:poseidon/modules', () => {
  throw new Error('@poseidon/dashboard/sdk loaded virtual:poseidon/modules')
})

it('loads without the compiled module list', async () => {
  const sdk = await import('./index')
  expect(typeof sdk.defineModule).toBe('function')
})
