import { describe, expect, it } from 'vitest'
import type { Contributor, ProviderEntry } from '@/modules/types'
import { agentCatalog, credentialSlotFor, modelProvider } from '@/lib/agentCatalog'

const Glyph = () => null
const acmeProvider: ProviderEntry = {
  id: 'acme',
  label: 'Acme',
  family: 'Acme',
  order: 15,
  vesselProvider: 'acme',
  owns: (m) => m.startsWith('acme/'),
  harnesses: [{ harness: 'acme-cli', tag: 'native' }],
  groups: () => [{ provider: 'acme', label: 'Acme', models: [{ value: 'acme/one', label: 'One', short: 'One' }] }],
  Glyph,
}
const acme: Contributor = {
  id: 'acme',
  agents: {
    harnesses: [{ id: 'acme-cli', label: 'Acme CLI', order: 5, defaultModel: 'acme/one', tint: 'red', Glyph }],
    providers: [acmeProvider],
  },
  credentials: [{ id: 'acme', order: 50, Slot: Glyph, errors: ['needs_acme_key'] }],
}

describe('agentCatalog', () => {
  it('orders the contributors by their order', () => {
    const late: Contributor = {
      id: 'late',
      agents: { harnesses: [{ id: 'late-cli', label: 'Late CLI', order: 1, defaultModel: 'acme/one', tint: 'blue', Glyph }], providers: [{ ...acmeProvider, id: 'late', order: 1 }] },
      credentials: [{ id: 'late', order: 10, Slot: Glyph }],
    }
    const c = agentCatalog([acme, late])
    expect(c.harnesses.map((h) => h.id)).toEqual(['late-cli', 'acme-cli'])
    expect(c.providers.map((p) => p.id)).toEqual(['late', 'acme'])
    expect(c.credentials.map((s) => s.id)).toEqual(['late', 'acme'])
    expect(modelProvider('acme/one', [acme])?.id).toBe('acme')
    expect(modelProvider('acme/one', [acme, late])?.id).toBe('late')
    expect(modelProvider('other/one', [acme])).toBeUndefined()
  })

  it('leaves a switched-off contributor out', () => {
    const c = agentCatalog([])
    expect(c.harnesses.map((h) => h.id)).not.toContain('acme-cli')
    expect(modelProvider('acme/one', [])).toBeUndefined()
  })

  it('maps a refused create to the credential slot that fixes it', () => {
    const vcs: Contributor = {
      id: 'vcs',
      credentials: [{ id: 'github', order: 100, kind: 'account', Slot: Glyph, errors: ['github_not_connected', 'vcs_not_connected'] }],
    }
    expect(credentialSlotFor({ status: 428, code: 'needs_acme_key' }, [acme])).toBe('acme')
    expect(credentialSlotFor({ status: 428, code: 'github_not_connected' }, [vcs])).toBe('github')
    expect(credentialSlotFor({ status: 428, code: 'vcs_not_connected' }, [vcs])).toBe('github')
    expect(credentialSlotFor({ status: 428, code: 'needs_acme_key' }, [])).toBeUndefined()
    expect(credentialSlotFor({ status: 400, code: 'module_disabled' }, [acme])).toBeUndefined()
  })
})
