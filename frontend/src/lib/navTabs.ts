import { useMemo } from 'react'
import { Inbox, MessageSquare, type LucideIcon } from 'lucide-react'
import { useUser } from '@/api/hooks'
import { persistedStore } from '@/lib/storage'
import { disabledModules, enabledModules, MODULES } from '@/modules/registry'
import type { ModuleNavTab, PoseidonModule } from '@/modules/types'
import { word } from '@/lib/wording'

// The destinations the desktop top bar can offer, grouped into the entries
// the rail renders, plus which of them this reader keeps and where they put them. The lists are the single
// source of the rail, its hover menus and the settings panel that edits them.
//
// Ids are the storage keys and are independent of the label, the route and the
// group: moving or renaming a destination keeps a reader's choice, changing an id
// resets it to shown. Feature modules add destinations (src/modules), so an id is
// any string.

export type NavTabId = string

export interface NavTab {
  id: NavTabId
  label: string
  path: string
  icon: LucideIcon
  // Route prefixes this destination owns, matched on whole segments; '/' matches only itself.
  match: string[]
}

const CORE_TABS: NavTab[] = [
  { id: 'chat', label: 'Chat', path: '/', icon: MessageSquare, match: ['/', '/new', '/chat'] },
  { id: 'inbox', label: 'For you', path: '/inbox', icon: Inbox, match: ['/inbox'] },
]

export type CoreNavGroupId = 'chat' | 'inbox'
export type NavGroupId = CoreNavGroupId | (string & {})

export interface NavGroup {
  // A NavGroupId, or `tab:<id>` for a page a reader put at the top level.
  id: string
  label: string
  icon: LucideIcon
  // In menu order; the first visible one is where a click on the group lands.
  tabs: NavTabId[]
  // Gives the group a phone tab bar entry, landing on the first of these it has, else on its first.
  mobileLanding?: NavTabId[]
}

// Core's groups in rail order, each with its slots in menu order; modules' groups (navGroups,
// then ones a tab names with groupLabel) follow.
const GROUP_SLOTS: (NavGroup & { id: CoreNavGroupId })[] = [
  { id: 'chat', label: 'Chat', icon: MessageSquare, tabs: ['chat'] },
  {
    id: 'inbox',
    get label() {
      return word('nav.inbox')
    },
    icon: Inbox,
    tabs: ['inbox'],
  },
]

// buildNav merges core's destinations with the modules' into the groups, and lists
// the destinations in group order (which is the order Settings shows them in).
export function buildNav(modules: PoseidonModule[]): { tabs: NavTab[]; groups: NavGroup[] } {
  const core = new Set(CORE_TABS.map((t) => t.id))
  const byId = new Map<NavTabId, NavTab>(CORE_TABS.map((t) => [t.id, t]))
  const moduleTabs: ModuleNavTab[] = []
  for (const m of modules) {
    for (const t of m.navTabs ?? []) {
      if (core.has(t.id)) {
        console.error(`[poseidon] module "${m.id}" nav tab "${t.id}" collides with a core tab; keeping core`)
        continue
      }
      if (byId.has(t.id)) {
        console.error(`[poseidon] module "${m.id}" nav tab "${t.id}" collides with another module tab; skipping`)
        continue
      }
      byId.set(t.id, t)
      moduleTabs.push(t)
    }
  }
  const order = new Map(moduleTabs.map((t) => [t.id, t.order ?? Infinity]))
  const slots: NavGroup[] = [...GROUP_SLOTS]
  for (const m of modules) {
    for (const g of m.navGroups ?? []) {
      if (slots.some((s) => s.id === g.id) || !g.id.trim() || g.id === NAV_ROOT || g.id.startsWith('tab:')) {
        console.error(`[poseidon] module "${m.id}" nav group "${g.id}" is taken or reserved; skipping`)
        continue
      }
      slots.push({ ...g, tabs: [] })
    }
  }
  const knownGroups = new Set<string>(slots.map((g) => g.id))
  const groups = slots.map((group) => {
    const own = [...new Set(moduleTabs.filter((t) => t.group === group.id).map((t) => t.id))]
    const slotted = group.tabs.filter((id) => core.has(id) || own.includes(id))
    return { ...group, tabs: [...slotted, ...own.filter((id) => !slotted.includes(id))] }
  })
  const custom = new Map<string, NavGroup>()
  for (const t of moduleTabs) {
    if (knownGroups.has(t.group)) continue
    if (!t.group.trim() || t.group === NAV_ROOT || t.group.startsWith('tab:')) {
      console.error(`[poseidon] nav tab "${t.id}" uses reserved or empty group "${t.group}"; skipping`)
      continue
    }
    let group = custom.get(t.group)
    if (!group) {
      group = { id: t.group, label: t.groupLabel ?? t.label, icon: t.groupIcon ?? t.icon, tabs: [] }
      custom.set(t.group, group)
    }
    if (!group.tabs.includes(t.id)) group.tabs.push(t.id)
  }
  const allGroups = [...groups, ...custom.values()]
  for (const group of allGroups) {
    group.tabs.sort((a, b) => (order.get(a) ?? -Infinity) - (order.get(b) ?? -Infinity))
  }
  return { tabs: allGroups.flatMap((g) => g.tabs).map((id) => byId.get(id)!), groups: allGroups }
}

// Built on first use, never at import: a module page that imports a core file reaching
// this one runs it while the registry is still initialising.
let nav: { tabs: NavTab[]; groups: NavGroup[]; byId: Map<NavTabId, NavTab>; offTabs: ModuleNavTab[] } | undefined

function model() {
  if (!nav) {
    const built = buildNav(enabledModules())
    const offTabs = disabledModules().flatMap((m) => m.navTabs ?? [])
    nav = { ...built, byId: new Map(built.tabs.map((t) => [t.id, t])), offTabs }
  }
  return nav
}

// The page a group's phone bar entry lands on, whose label and icon the entry takes.
export function mobileLanding(group: NavGroup, nav: { tabs: NavTab[] } = model()): NavTab | undefined {
  const id = (group.mobileLanding ?? []).find((t) => group.tabs.includes(t)) ?? group.tabs[0]
  return nav.tabs.find((t) => t.id === id)
}

// Every destination this deployment has: core's plus each enabled module's.
export function allNavTabs(): NavTab[] {
  return model().tabs
}

export function allNavGroups(): NavGroup[] {
  return model().groups
}

export function navTab(id: NavTabId): NavTab {
  return model().byId.get(id)!
}

export function navGroupOf(id: NavTabId): NavGroup {
  return allNavGroups().find((g) => g.tabs.includes(id))!
}

function owns(prefix: string, pathname: string): boolean {
  if (prefix === '/') return pathname === '/'
  return pathname === prefix || pathname.startsWith(prefix + '/')
}

// navLocate names the destination a route belongs to, or undefined for one that
// belongs to none (Settings). Detail routes light their list's destination.
export function navLocate(pathname: string): NavTabId | undefined {
  return allNavTabs().find((tab) => tab.match.some((prefix) => owns(prefix, pathname)))?.id
}

// navGroupAt names the rail entry a route belongs to under the reader's layout. A switched-off module's route keeps the
// group its tab would sit in, so its "not enabled" page still shows the group's other pages.
export function navGroupAt(
  pathname: string,
  offTabs: ModuleNavTab[] = model().offTabs,
  layout: NavLayout = navLayoutNow(),
): NavGroup | undefined {
  const groups = layoutGroups(layout)
  const current = navLocate(pathname)
  if (current) return groups.find((g) => g.tabs.includes(current))
  const off = offTabs.find((tab) => tab.match.some((prefix) => owns(prefix, pathname)))
  return off && groups.find((g) => g.id === off.group)
}

export interface NavGroupView {
  group: NavGroup
  tabs: NavTab[]
}

// navGroups is what the rail renders: each entry of the reader's layout with the
// destinations they keep, minus entries left with none. The current page's destination
// stays even when the reader hid it, so the open page never loses its tab; one they may
// not open (denied) never shows.
export function navGroups(
  hidden: ReadonlySet<NavTabId>,
  current?: NavTabId,
  layout: NavLayout = navLayoutNow(),
  denied: ReadonlySet<NavTabId> = new Set(),
): NavGroupView[] {
  return layoutGroups(layout, permittedGroups(denied)).map((group) => ({
    group,
    tabs: group.tabs.filter((id) => id === current || !hidden.has(id)).map(navTab),
  })).filter((view) => view.tabs.length > 0)
}

// permittedGroups is every group without the destinations the person may not open.
export function permittedGroups(denied: ReadonlySet<NavTabId>, groups: NavGroup[] = allNavGroups()): NavGroup[] {
  if (denied.size === 0) return groups
  return groups.map((g) => ({ ...g, tabs: g.tabs.filter((id) => !denied.has(id)) }))
}

// A reader's arrangement of the rail. place sends a destination to another group, or to
// NAV_ROOT for an entry of its own; order lists entry ids. Unknown ids in either are ignored.
export interface NavLayout {
  place: Readonly<Record<NavTabId, string>>
  order: readonly string[]
}

export const NAV_ROOT = 'root'
export const DEFAULT_NAV_LAYOUT: NavLayout = { place: {}, order: [] }

// Chat is the app's home and its layout keys on the chat group, so it neither moves nor takes guests.
export function navTabMovable(id: NavTabId): boolean {
  return id !== 'chat'
}

export function navGroupTargets(): NavGroup[] {
  return allNavGroups().filter((g) => g.id !== 'chat')
}

const rootEntryId = (id: NavTabId) => `tab:${id}`

// layoutGroups is every rail entry under layout, empty groups too: a top-level page sits after its home
// group by default, and an entry the order doesn't name follows the nearest one it doesn't name either.
export function layoutGroups(layout: NavLayout, groups: NavGroup[] = allNavGroups()): NavGroup[] {
  const targets = new Set(groups.map((g) => g.id).filter((id) => id !== 'chat'))
  const placeOf = (id: NavTabId, home: string) => {
    const to = layout.place[id]
    if (!to || !navTabMovable(id)) return home
    return to === NAV_ROOT || targets.has(to) ? to : home
  }
  const stay = new Map(groups.map((g) => [g.id, g.tabs.filter((id) => placeOf(id, g.id) === g.id)]))
  const movedIn = new Map<string, NavTabId[]>()
  for (const g of groups) {
    for (const id of g.tabs) {
      const to = placeOf(id, g.id)
      if (to !== g.id && to !== NAV_ROOT) movedIn.set(to, [...(movedIn.get(to) ?? []), id])
    }
  }
  const defaults = groups.flatMap((g) => [
    { ...g, tabs: [...stay.get(g.id)!, ...(movedIn.get(g.id) ?? [])] },
    ...g.tabs.filter((id) => placeOf(id, g.id) === NAV_ROOT).flatMap((id) => {
      const tab = model().byId.get(id)
      return tab ? [{ id: rootEntryId(id), label: tab.label, icon: tab.icon, tabs: [id] }] : []
    }),
  ])
  const byId = new Map(defaults.map((e) => [e.id, e]))
  const named = new Set(layout.order)
  const ordered = [...named].filter((id) => byId.has(id))
  defaults.forEach((entry, i) => {
    if (named.has(entry.id)) return
    const earlier = defaults.slice(0, i).reverse()
    const before = earlier.find((e) => !named.has(e.id)) ?? earlier.find((e) => named.has(e.id))
    ordered.splice(before ? ordered.indexOf(before.id) + 1 : 0, 0, entry.id)
  })
  return ordered.map((id) => byId.get(id)!)
}

// The ids any module could contribute, so a module switched off here keeps the reader's choice for when it comes back.
function knownIds(): Set<string> {
  return new Set<string>([...CORE_TABS, ...MODULES.flatMap((m) => m.navTabs ?? [])].map((t) => t.id))
}

// Stored as the hidden set so newly added destinations arrive visible.
const hiddenStore = persistedStore<Set<NavTabId>>('hiddenNavTabs', {
  parse: (raw) => {
    if (!raw) return new Set()
    const ids = knownIds()
    try {
      const arr = JSON.parse(raw)
      if (!Array.isArray(arr)) return new Set()
      return new Set(arr.filter((v): v is NavTabId => typeof v === 'string' && ids.has(v)))
    } catch {
      return new Set()
    }
  },
  serialize: (v) => JSON.stringify([...v]),
  crossTab: true,
})

const layoutStore = persistedStore<NavLayout>('navLayout', {
  parse: (raw) => {
    if (!raw) return DEFAULT_NAV_LAYOUT
    try {
      const v = JSON.parse(raw)
      const place = v && typeof v.place === 'object' && !Array.isArray(v.place) ? v.place : {}
      return {
        place: Object.fromEntries(Object.entries(place).filter((e): e is [string, string] => typeof e[1] === 'string')),
        order: Array.isArray(v?.order) ? v.order.filter((id: unknown): id is string => typeof id === 'string') : [],
      }
    } catch {
      return DEFAULT_NAV_LAYOUT
    }
  },
  serialize: JSON.stringify,
  crossTab: true,
})

export function setNavTabShown(id: NavTabId, shown: boolean) {
  setNavTabsShown([id], shown)
}

export function setNavTabsShown(ids: NavTabId[], shown: boolean) {
  const current = hiddenStore.get()
  const next = new Set(current)
  for (const id of ids) {
    if (shown) next.delete(id)
    else next.add(id)
  }
  if (next.size === current.size) return
  hiddenStore.set(next)
}

export function showAllNavTabs() {
  if (hiddenStore.get().size === 0) return
  hiddenStore.set(new Set())
}

export function useHiddenNavTabs(): Set<NavTabId> {
  return hiddenStore.use()
}

// deniedNavTabs are the destinations of the modules the person may not open (User.hiddenModules).
export function deniedNavTabs(hiddenModules: string[] | undefined): Set<NavTabId> {
  const ids = new Set(hiddenModules ?? [])
  return new Set(MODULES.filter((m) => ids.has(m.id)).flatMap((m) => (m.navTabs ?? []).map((t) => t.id as NavTabId)))
}

// useDeniedNavTabs is deniedNavTabs for the signed-in person: every navigation surface leaves them out.
export function useDeniedNavTabs(): Set<NavTabId> {
  const hiddenModules = useUser().data?.hiddenModules
  return useMemo(() => deniedNavTabs(hiddenModules), [hiddenModules])
}

// usePermittedNav is the destinations and groups the signed-in person may open.
export function usePermittedNav(): { tabs: NavTab[]; groups: NavGroup[] } {
  const denied = useDeniedNavTabs()
  return useMemo(() => ({ tabs: allNavTabs().filter((t) => !denied.has(t.id)), groups: permittedGroups(denied) }), [denied])
}

export const navLayoutNow = (): NavLayout => layoutStore.get()

export function useNavLayout(): NavLayout {
  return layoutStore.use()
}

// placeNavTab puts a destination in group `to`, or at NAV_ROOT; its home group clears the choice.
export function placeNavTab(id: NavTabId, to: string) {
  const { place, order } = layoutStore.get()
  const next = { ...place }
  if (to === navGroupOf(id).id) delete next[id]
  else next[id] = to
  layoutStore.set({ place: next, order })
}

// moveNavEntry swaps the entry with its neighbour among the entries the rail can show.
export function moveNavEntry(entryId: string, by: -1 | 1) {
  const layout = layoutStore.get()
  const ids = layoutGroups(layout).filter((g) => g.tabs.length > 0).map((g) => g.id)
  const i = ids.indexOf(entryId)
  const j = i + by
  if (i < 0 || j < 0 || j >= ids.length) return
  ;[ids[i], ids[j]] = [ids[j], ids[i]]
  layoutStore.set({ ...layout, order: ids })
}

export function resetNavLayout() {
  layoutStore.set(DEFAULT_NAV_LAYOUT)
}

export function navLayoutIsDefault(layout: NavLayout): boolean {
  return Object.keys(layout.place).length === 0 && layout.order.length === 0
}
