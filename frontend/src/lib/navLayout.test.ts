import { describe, expect, it, vi } from 'vitest'
import { MODULES } from '@/modules/registry'
import { defineModule } from '@/modules/types'
import {
  allNavTabs,
  buildNav,
  DEFAULT_NAV_LAYOUT,
  deniedNavTabs,
  mobileLanding,
  NAV_ROOT,
  navGroupAt,
  navGroupOf,
  navGroups,
  navLocate,
  type NavLayout,
  type NavTabId,
} from './navTabs'

// The nav built from fixture modules, whichever modules this build compiles in.
vi.mock('@/modules/registry', async () => (await import('@/test/navFixture')).fixtureRegistry())

describe('navLocate', () => {
  it.each([
    ['/', 'chat'],
    ['/new', 'chat'],
    ['/chat/session-abc', 'chat'],
    ['/milestones/web-v2', 'tasks'],
    ['/sketches', 'sketches'],
    ['/scratch', 'scratch'],
    ['/deltas/web', 'deltas'],
    ['/settings', undefined],
    ['/boardroom', undefined],
    ['/chatter', undefined],
  ] as [string, NavTabId | undefined][])('puts %s under %s, matching whole segments only', (route, tab) => {
    expect(navLocate(route)).toBe(tab)
  })
})

describe('navGroupOf', () => {
  it('finds a destination\'s group', () => {
    expect(navGroupOf('runs').id).toBe('inbox')
    expect(navGroupOf('sketches').id).toBe('writing')
  })
})

describe('navGroups', () => {
  const ids = (hidden: NavTabId[], current?: NavTabId, denied: NavTabId[] = []) =>
    Object.fromEntries(
      navGroups(new Set(hidden), current, DEFAULT_NAV_LAYOUT, new Set(denied)).map((v) => [v.group.id, v.tabs.map((t) => t.id)]),
    )

  it('lists every kept destination in group order', () => {
    expect(ids([])).toEqual({
      chat: ['chat'],
      inbox: ['inbox', 'runs'],
      writing: ['alpha', 'beta', 'sketches', 'scratch'],
      plan: ['tasks', 'queue'],
      gamma: ['gamma'],
      tools: ['deltas', 'timers'],
    })
  })

  it('drops Write runs where its module is off', () => {
    const inbox = buildNav(MODULES.filter((m) => m.id !== 'write-runs')).groups.find((g) => g.id === 'inbox')!
    expect(inbox.tabs).toEqual(['inbox'])
  })

  it('drops hidden destinations and groups left empty', () => {
    const view = ids(['deltas', 'timers', 'sketches'])
    expect(view.tools).toBeUndefined()
    expect(view.writing).toEqual(['alpha', 'beta', 'scratch'])
  })

  it('keeps the open page even when it is hidden', () => {
    expect(ids(['sketches'], 'sketches').writing).toContain('sketches')
    expect(ids(['runs'], 'runs').inbox).toEqual(['inbox', 'runs'])
  })

  it('leaves out the pages of a module the person may not open, even the open one', () => {
    const owner = MODULES.find((m) => m.navTabs?.some((t) => t.id === 'runs'))!
    const denied = [...deniedNavTabs([owner.id])]
    expect(denied).toContain('runs')
    expect(ids([], 'runs', denied).inbox).toEqual(['inbox'])
  })
})

describe('navGroups under a layout', () => {
  const entries = (layout: NavLayout) => navGroups(new Set(), undefined, layout).map((v) => `${v.group.id}:${v.tabs.map((t) => t.id).join(',')}`)

  it.each<[string, NavLayout, string[]]>([
    ['puts a top-level page right after its home group', { place: { deltas: NAV_ROOT }, order: [] }, ['tools:timers', 'tab:deltas:deltas']],
    ['moves a page into another group, after its own pages', { place: { deltas: 'plan' }, order: [] }, ['plan:tasks,queue,deltas']],
    ['drops a group left with nothing', { place: { gamma: 'plan' }, order: [] }, ['plan:tasks,queue,gamma', 'tools:deltas,timers']],
    ['ignores a move of Chat, into Chat or to an unknown group', { place: { chat: NAV_ROOT, sketches: 'chat', runs: 'nowhere' }, order: [] }, ['chat:chat', 'inbox:inbox,runs']],
    [
      'follows the order, keeping an entry it misses after its predecessor',
      { place: { deltas: NAV_ROOT, alpha: NAV_ROOT }, order: ['tab:deltas', 'chat', 'inbox', 'writing', 'gone'] },
      ['tab:deltas:deltas', 'chat:chat', 'inbox:inbox,runs', 'writing:beta,sketches,scratch', 'tab:alpha:alpha', 'plan:tasks,queue'],
    ],
  ])('%s', (_, layout, expected) => {
    const got = entries(layout)
    const at = got.indexOf(expected[0])
    expect(at).toBeGreaterThanOrEqual(0)
    expect(got.slice(at, at + expected.length)).toEqual(expected)
    if (layout.place.gamma) expect(got.some((e) => e.startsWith('gamma:'))).toBe(false)
  })

  it('opens the entry a page was moved to', () => {
    expect(navGroupAt('/deltas', [], { place: { deltas: NAV_ROOT }, order: [] })?.id).toBe('tab:deltas')
    expect(navGroupAt('/deltas', [], DEFAULT_NAV_LAYOUT)?.id).toBe('tools')
  })
})

describe('buildNav', () => {
  const writing = (modules: Parameters<typeof buildNav>[0]) => buildNav(modules).groups.find((g) => g.id === 'writing')!.tabs

  it('leaves a switched-off module out of its group and the destinations', () => {
    expect(writing(MODULES.filter((m) => m.id === 'nav-groups'))).toEqual([])
    expect(buildNav([]).tabs.map((t) => t.id)).not.toContain('sketches')
    expect(buildNav([]).tabs.map((t) => t.id)).not.toContain('beta')
    expect(buildNav([]).tabs.map((t) => t.id)).not.toContain('scratch')
  })

  it('puts a module destination at its slot, or last in its group', () => {
    const extra = defineModule({
      id: 'drafts',
      title: 'Drafts',
      routes: [],
      navTabs: [{ id: 'drafts', label: 'Drafts', path: '/drafts', icon: allNavTabs()[0].icon, match: ['/drafts'], group: 'writing' }],
    })
    expect(writing([...MODULES, extra])).toEqual(['alpha', 'beta', 'sketches', 'scratch', 'drafts'])
    expect(buildNav([...MODULES, extra]).tabs.map((t) => t.id).slice(3, 8)).toEqual(['alpha', 'beta', 'sketches', 'scratch', 'drafts'])
  })

  it('appends custom nav groups with groupLabel/groupIcon and skips taken, reserved or blank group ids', () => {
    const icon = allNavTabs()[0].icon
    const altIcon = allNavTabs()[1].icon
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    const custom = defineModule({
      id: 'analytics',
      title: 'Analytics',
      routes: [],
      navGroups: [{ id: 'chat', label: 'Taken', icon }],
      navTabs: [
        { id: 'metrics', label: 'Metrics', path: '/metrics', icon, match: ['/metrics'], group: 'insights', groupLabel: 'Insights', groupIcon: altIcon },
        { id: 'funnels', label: 'Funnels', path: '/funnels', icon, match: ['/funnels'], group: 'insights' },
        { id: 'alerts', label: 'Alerts', path: '/alerts', icon, match: ['/alerts'], group: 'monitoring' },
        { id: 'bad-root', label: 'Root', path: '/bad-root', icon, match: ['/bad-root'], group: NAV_ROOT },
        { id: 'bad-tab', label: 'Tab', path: '/bad-tab', icon, match: ['/bad-tab'], group: 'tab:x' },
        { id: 'bad-empty', label: 'Empty', path: '/bad-empty', icon, match: ['/bad-empty'], group: '   ' },
      ],
    })
    const built = buildNav([custom])
    const insights = built.groups.find((g) => g.id === 'insights')
    const monitoring = built.groups.find((g) => g.id === 'monitoring')
    expect(insights).toEqual({ id: 'insights', label: 'Insights', icon: altIcon, tabs: ['metrics', 'funnels'] })
    expect(monitoring).toEqual({ id: 'monitoring', label: 'Alerts', icon, tabs: ['alerts'] })
    expect(built.tabs.map((t) => t.id)).toEqual(expect.arrayContaining(['metrics', 'funnels', 'alerts']))
    expect(built.tabs.map((t) => t.id)).not.toEqual(expect.arrayContaining(['bad-root', 'bad-tab', 'bad-empty']))
    expect(errSpy).toHaveBeenCalledTimes(4)
    errSpy.mockRestore()
  })
})

describe('mobileLanding', () => {
  const group = (id: string, nav = buildNav(MODULES)) => nav.groups.find((g) => g.id === id)!

  it("lands a group on the first page its mobileLanding names, else on its first page", () => {
    expect(mobileLanding(group('plan'))).toMatchObject({ id: 'tasks', label: 'Tasks', path: '/tasks' })
    expect(mobileLanding(group('writing'))).toMatchObject({ id: 'sketches', label: 'Sketches', path: '/sketches' })
    expect(mobileLanding(group('plan', buildNav(MODULES.filter((m) => m.id !== 'tasks'))))).toBeUndefined()
    const withoutTasks = { ...group('plan'), tabs: ['queue'] }
    expect(mobileLanding(withoutTasks)?.id).toBe('queue')
  })
})
