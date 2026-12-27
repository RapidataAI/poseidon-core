import { describe, expect, it } from 'vitest'
import type { AgentProfile, PackEntry, SecretEntry } from '@/api/types'
import { toLayers } from '@/lib/layers'
import { takes } from '@/lib/profileLens'

const pack = (name: string, scope: PackEntry['scope'], skills: string[], rules: string[] = []): PackEntry => ({
  name,
  scope,
  skills: skills.map((s) => ({ name: s, description: '', path: `skills/${s}/SKILL.md` })),
  rules: rules.map((r) => ({ name: r, scoped: false, path: `rules/${r}.md` })),
  required: true,
  on: true,
  rev: 1,
})

const [you, org, platform] = toLayers([
  pack('user/riley', 'user', ['mine']),
  pack('org/example', 'org', ['ticket-triage', 'triage-alerts'], ['rules']),
  pack('platform', 'platform', ['tickets'], ['rules']),
])

const profile = {
  name: 'tickets-triage',
  moduleTitle: 'Tickets',
  pack: 'org/example',
  allow: { secrets: ['SERP_API_KEY'], mcp: [] },
  spec: { skills: ['tickets', 'ticket-triage'], secrets: ['SERP_API_KEY'], mcp: [], model: '', effort: '', deny: [] },
  available: [
    { name: 'tickets', pack: 'platform', description: '' },
    { name: 'ticket-triage', pack: 'org/example', description: '' },
  ],
} as unknown as AgentProfile

const secrets: SecretEntry[] = [
  { name: 'SERP_API_KEY', layer: 'org', hint: '', source: 'managed', winning: true },
  { name: 'METRICS_API_KEY', layer: 'org', hint: '', source: 'managed', winning: true },
]

const view = (rows: { name: string; take: string; why?: string }[]) => rows.map((r) => [r.name, r.why ?? r.take])

describe('takes', () => {
  it('shows what a profile takes from each layer, and why it cannot take the rest', () => {
    expect(view(takes(you, profile, secrets).skills)).toEqual([['mine', 'never your own']])
    expect(view(takes(org, profile, secrets).skills)).toEqual([['ticket-triage', 'gets'], ['triage-alerts', 'not offered to profiles']])
    expect(view(takes(org, profile, secrets).rules)).toEqual([['rules/rules.md', "replaced by the profile's brief"]])
    expect(view(takes(org, profile, secrets).secrets)).toEqual([['SERP_API_KEY', 'gets'], ['METRICS_API_KEY', "Tickets doesn't allow it"]])
    expect(view(takes(platform, profile, secrets).rules)).toEqual([['rules/rules.md', 'gets']])
  })

  it('gives your own chats everything a layer has', () => {
    expect(view(takes(org, undefined, secrets).skills)).toEqual([['ticket-triage', 'gets'], ['triage-alerts', 'gets']])
    expect(view(takes(you, undefined, secrets).skills)).toEqual([['mine', 'gets']])
  })

  it('skips a rule a more specific pack replaces', () => {
    const [gated] = toLayers([{ ...pack('platform', 'platform', []), rules: [{ name: 'ship', scoped: false, path: 'rules/ship.md', replacedBy: 'org/example' }] }])
    expect(view(takes(gated, undefined, secrets).rules)).toEqual([['rules/ship.md', 'replaced by org/example']])
  })
})
