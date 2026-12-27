import { createElement } from 'react'
import { FileText, FolderKanban, Wrench } from 'lucide-react'
import { readRuntimeConfig } from '@/lib/runtimeConfig'
import { defineModule, type ModuleNavTab, type PoseidonModule } from '@/modules/types'

type Tab = [id: string, label: string, group: ModuleNavTab['group'], match?: string[]]

// fixtureModule is a module with only destinations, each page at its tab's path.
function fixtureModule(id: string, tabs: Tab[]): PoseidonModule {
  return defineModule({
    id,
    title: tabs[0][1],
    routes: tabs.map(([tab]) => ({ path: `${tab}/*`, element: createElement('p', null, tab) })),
    navTabs: tabs.map(([tab, label, group, match]) => ({ id: tab, label, path: `/${tab}`, icon: FileText, match: match ?? [`/${tab}`], group })),
  })
}

// Destinations in several groups, standing in for the modules a deployment compiles in, so core's
// nav tests need none of them.
export const NAV_FIXTURE: PoseidonModule[] = [
  fixtureModule('write-runs', [['runs', 'Write runs', 'inbox']]),
  defineModule({
    id: 'nav-groups',
    title: 'Groups',
    routes: [],
    navGroups: [
      { id: 'writing', label: 'Writing', icon: FileText, mobileLanding: ['sketches'] },
      { id: 'plan', label: 'Plan', icon: FolderKanban, mobileLanding: ['tasks'] },
      { id: 'tools', label: 'Tools', icon: Wrench },
    ],
  }),
  fixtureModule('alpha', [['alpha', 'Alpha', 'writing']]),
  fixtureModule('beta', [['beta', 'Beta', 'writing']]),
  fixtureModule('sketches', [['sketches', 'Sketches', 'writing']]),
  fixtureModule('scratch', [['scratch', 'Scratch', 'writing']]),
  fixtureModule('tasks', [['tasks', 'Tasks', 'plan', ['/tasks', '/milestones']], ['queue', 'Queue', 'plan']]),
  fixtureModule('gamma', [['gamma', 'Gamma', 'gamma']]),
  fixtureModule('deltas', [['deltas', 'Deltas', 'tools']]),
  fixtureModule('timers', [['timers', 'Timers', 'tools']]),
]

// fixtureRegistry stands in for '@/modules/registry' (vi.mock): the runtime config's fixture ids on, or
// every fixture module when it holds only core's default setup ids; an empty list turns all off.
export function fixtureRegistry() {
  const enabledModules = (enabled = readRuntimeConfig().modules) => {
    if (!enabled) return NAV_FIXTURE
    if (enabled.length === 0) return []
    const fixture = NAV_FIXTURE.filter((m) => enabled.includes(m.id))
    if (fixture.length === 0 || (enabled.includes('dump') && fixture.every((m) => m.id === 'write-runs'))) {
      return NAV_FIXTURE
    }
    return fixture
  }
  const disabledModules = (enabled?: string[]) => NAV_FIXTURE.filter((m) => !enabledModules(enabled).includes(m))
  return { MODULES: NAV_FIXTURE, enabledModules, disabledModules }
}
