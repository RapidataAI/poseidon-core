import { useContext } from 'react'
import {
  useInbox,
  useNavigation,
  useUser,
} from '@/api/hooks'
import { hasUnseen, inboxTotal } from '@/lib/inbox'
import { useInboxSeen } from '@/lib/inboxSeen'
import type { NavTabId } from '@/lib/navTabs'
import { IsolatedNavBadgesContext } from '@/modules/hookContexts'
import { enabledModules } from '@/modules/registry'

export interface NavBadge {
  count?: number
  // highlight paints the count with the accent and a pulse: something here is yours to act on.
  highlight?: boolean
  // calm keeps a quiet status tint after the viewer acknowledged it, without pulsing.
  calm?: boolean
}

export interface NavBadges {
  // A destination without an entry shows no count; a module tab's comes from its badge hook.
  tabs: Partial<Record<NavTabId, NavBadge>>
  // What each destination adds to the badge of the rail entry holding it: only what waits on
  // the viewer, so inventory counts (cards, notes, environments) stay on the destination.
  waiting: Partial<Record<NavTabId, NavBadge>>
}

// groupBadge is a rail entry's badge: what its kept destinations say waits on the viewer.
export function groupBadge(badges: NavBadges, tabs: { id: NavTabId }[]): NavBadge {
  const parts = tabs.flatMap((t) => badges.waiting[t.id] ?? [])
  if (parts.length === 0) return {}
  return { count: parts.reduce((n, b) => n + (b.count ?? 0), 0), highlight: parts.some((b) => !!b.highlight) }
}

// useNavigationBadge is key's badge from the navigation snapshot: none while it loads or when
// the gateway could not read it, never a false zero.
export function useNavigationBadge(key: string): NavBadge {
  const { data } = useNavigation()
  const b = data?.tabs[key]
  return b?.available ? { count: b.count, highlight: b.highlight } : {}
}

// useNavBadges is the one place the top bar's numbers come from, so the rail, its
// hover menus and the subtab strip agree and share one set of queries.
export function useNavBadges(): NavBadges {
  const { data: user } = useUser()
  const { data: inbox } = useInbox(user?.id)
  const { seen } = useInboxSeen(user?.id)
  const isolated = useContext(IsolatedNavBadgesContext)
  // Inside ModuleHooksProvider (live app), module badge hooks ran in per-module SlotBoundaries;
  // bare unit tests without the provider fall back to direct invocation.
  let moduleTabEntries: Partial<Record<NavTabId, NavBadge>>
  let moduleGroupEntries: Partial<Record<NavTabId, NavBadge>>
  if (isolated) {
    moduleTabEntries = isolated.tabs
    moduleGroupEntries = isolated.waiting
  } else {
    const navTabs = enabledModules().flatMap((m) => m.navTabs ?? [])
    moduleTabEntries = Object.fromEntries(navTabs.flatMap((t) => (t.badge ? [[t.id, t.badge()] as const] : [])))
    moduleGroupEntries = Object.fromEntries(navTabs.flatMap((t) => (t.groupBadge ? [[t.id, t.groupBadge()] as const] : [])))
  }

  const inboxCount = inbox ? inboxTotal(inbox.counts) : 0
  const inboxUnseen = !!inbox && hasUnseen(inbox, seen)

  const waiting: Partial<Record<NavTabId, NavBadge>> = {
    inbox: { count: inboxCount, highlight: inboxUnseen },
    ...moduleGroupEntries,
  }

  return {
    tabs: {
      chat: {},
      inbox: { count: inboxCount, highlight: inboxUnseen },
      ...moduleTabEntries,
    },
    waiting,
  }
}
