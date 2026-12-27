import { describe, expect, it } from 'vitest'
import '@/modules/install'
import appSource from '../App.tsx?raw'
import { MODULES } from '@/modules/registry'
import { NAV_FIXTURE } from '@/test/navFixture'
import { buildNav, allNavGroups, allNavTabs, navLocate } from './navTabs'

// Every route the app registers, read from App.tsx itself plus the feature modules',
// so a new page without an owning destination fails here instead of lighting nothing
// in the top bar.
const ROUTES = [
  ...[...appSource.matchAll(/<Route (?:index|path="([^"]*)")/g)].map((m) => (m[1] === undefined ? '/' : '/' + m[1])),
  ...MODULES.flatMap((m) => m.routes.map((r) => '/' + r.path)),
]
  .filter((p) => p !== '/*')
  .map((p) => p.replace(/:[A-Za-z]+/g, 'x1'))

// Settings is reached from the gear icon, not from a group.
const UNOWNED = new Set(['/settings', '/settings/x1', '/settings/modules/x1'])

describe('navLocate', () => {
  it('reads the route table', () => {
    expect(ROUTES).toContain('/inbox')
    expect(ROUTES).toContain('/settings/x1')
  })

  it.each(ROUTES.filter((r) => !UNOWNED.has(r)))('gives %s an owning destination', (route) => {
    expect(navLocate(route)).toBeDefined()
  })
})

describe('allNavGroups', () => {
  it('places every destination in exactly one group', () => {
    const placed = allNavGroups().flatMap((g) => g.tabs)
    expect(new Set(placed).size).toBe(placed.length)
    expect([...placed].sort()).toEqual(allNavTabs().map((t) => t.id).sort())
  })
})

describe('module tab ordering', () => {
  const slots = {
    inbox: ['omega', 'runs'],
    writing: ['alpha', 'beta', 'sketches', 'scratch', 'epsilon', 'zeta'],
    plan: ['tasks', 'queue', 'requests'],
    tools: ['eta', 'theta', 'deltas', 'timers', 'iota'],
  }
  const groups = NAV_FIXTURE.find((m) => m.id === 'nav-groups')!
  const modules = Object.entries(slots).flatMap(([group, ids]) =>
    ids.map((id, index) => {
      if (id === 'runs') return MODULES.find((m) => m.id === 'write-runs')!
      const tab = { ...NAV_FIXTURE[0].navTabs![0], id, group, order: (index + 1) * 10 }
      return { ...NAV_FIXTURE[0], id, navTabs: [tab] }
    }),
  ).reverse()

  it('keeps unranked destinations in registry order after every numbered slot', () => {
    const unranked = ['kappa', 'lambda', 'mu'].map((id) => ({
      ...NAV_FIXTURE[0],
      id,
      navTabs: [{ ...NAV_FIXTURE[0].navTabs![0], id, group: 'tools', order: undefined }],
    }))
    for (const registry of [unranked, [...unranked].reverse()]) {
      const built = buildNav([groups, ...registry, ...modules])
      expect(built.groups.find((g) => g.id === 'tools')?.tabs).toEqual([
        ...slots.tools,
        ...registry.map((m) => m.id),
      ])
    }
  })

  it('keeps Inbox, a module tab and Runs in order even when Runs registers first', () => {
    const runs = modules.find((m) => m.id === 'write-runs')!
    const omega = modules.find((m) => m.id === 'omega')!
    expect(runs.navTabs).toContainEqual(expect.objectContaining({ id: 'runs', group: 'inbox', order: 20 }))
    for (const registry of [[runs, omega], [omega, runs]]) {
      const built = buildNav(registry)
      expect(built.groups.find((group) => group.id === 'inbox')?.tabs).toEqual(['inbox', 'omega', 'runs'])
    }
  })

  it.each([
    { name: 'full', enabled: modules, expected: { ...slots, inbox: ['inbox', 'omega', 'runs'] } },
    {
      name: 'partial',
      enabled: modules.filter((m) => ['write-runs', 'sketches', 'zeta', 'tasks', 'requests', 'deltas', 'iota'].includes(m.id)),
      expected: { inbox: ['inbox', 'runs'], writing: ['sketches', 'zeta'], plan: ['tasks', 'requests'], tools: ['deltas', 'iota'] },
    },
  ])('orders $name groups independently of registration order', ({ enabled, expected }) => {
    const built = buildNav([groups, ...enabled])
    expect(Object.fromEntries(built.groups.map((g) => [g.id, g.tabs]))).toEqual({ chat: ['chat'], ...expected })
  })
})
