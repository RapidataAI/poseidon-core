import { useMemo, useSyncExternalStore } from 'react'
import { useParams } from 'react-router-dom'
import { useSidebar } from '@/api/hooks'
import type { Chat, SidebarResponse } from '@/api/types'
import { usePendingKinds } from '@/lib/pendingAction'
import { sidebarMoveOf } from '@/lib/sidebarMoves'
import { useSidebarFolds } from '@/lib/sidebarFold'
import { ls } from '@/lib/storage'

// What the sidebar asks the server for beyond its tab, shared by every component drawing the same list:
// rows each section holds past its first page, and the roots whose every sub-chat it shows.
let state: { rows: Record<string, number>; expand: string[]; searching: boolean } = { rows: {}, expand: [], searching: false }
const listeners = new Set<() => void>()
const subscribe = (fn: () => void) => {
  listeners.add(fn)
  return () => listeners.delete(fn)
}
const set = (next: typeof state) => {
  state = next
  for (const fn of listeners) fn()
}

const TAB_KEY = 'sidebarTab'
let tab = ls.get(TAB_KEY) ?? ''

// setSidebarTab picks the tab a layout with a tab bar shows, by its rules id.
export function setSidebarTab(id: string) {
  tab = id
  ls.set(TAB_KEY, id)
  for (const fn of listeners) fn()
}

// useSidebarTab is the tab the reader picked; "" is the rules' first.
export function useSidebarTab(): string {
  return useSyncExternalStore(subscribe, () => tab)
}

// showMoreRows asks for one more page of a section that holds held rows now.
export function showMoreRows(section: string, held: number, page: number) {
  set({ ...state, rows: { ...state.rows, [section]: held + page } })
}

// setSidebarSearching asks for every section's rows while the reader filters the list.
export function setSidebarSearching(searching: boolean) {
  if (state.searching !== searching) set({ ...state, searching })
}

const tz = (() => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone
  } catch {
    return ''
  }
})()

// useSidebarView is the reader's chats placed by their rules for tab ("" the first). The open chat is
// always located, so its row is loaded whatever page its section is on.
export function useSidebarView(tab: string) {
  const { chatId } = useParams()
  const s = useSyncExternalStore(subscribe, () => state)
  const folds = useSidebarFolds()
  // A section's own fold is stored under its id; group and pin-group keys carry a colon.
  // A section's own fold is stored under its id, a group's under group:<section>:<key>.
  const { open, shut, gopen, gshut } = useMemo(() => {
    const pick = (keys: [string, boolean][], v: boolean) => keys.filter(([, x]) => x === v).map(([k]) => k).sort()
    const all = Object.entries(folds)
    const ids = all.filter(([k]) => !k.includes(':'))
    const groups = all.filter(([k]) => k.startsWith('group:')).map(([k, v]): [string, boolean] => [k.slice('group:'.length), v])
    return { open: pick(ids, true), shut: pick(ids, false), gopen: pick(groups, true), gshut: pick(groups, false) }
  }, [folds])
  return useSidebar({
    tab,
    rows: s.rows,
    tz,
    expand: s.expand,
    locate: chatId,
    open: s.searching ? ['*'] : open,
    shut: s.searching ? [] : shut,
    gopen,
    gshut,
  })
}

// useSidebarMoves is where each chat with a pending move goes, by chat id.
export function useSidebarMoves(): ReadonlyMap<string, string> {
  const pending = usePendingKinds()
  return useMemo(() => {
    const out = new Map<string, string>()
    for (const [kind, ids] of pending) {
      const to = sidebarMoveOf(kind)
      if (to) for (const id of ids) out.set(id, to)
    }
    return out
  }, [pending])
}

// applySidebarMoves takes each moved top-level row out of its section and puts it at the top of
// its target's first group. Copies stay where they are.
export function applySidebarMoves(view: SidebarResponse, moved: ReadonlyMap<string, string>): SidebarResponse {
  if (moved.size === 0) return view
  const taken = new Map<string, Chat>()
  const sections = view.sections.map((s) => {
    if (s.copies) return s
    const groups = s.groups.map((g) => ({
      ...g,
      chats: g.chats.filter((c) => {
        const to = moved.get(c.id)
        if (!to || to === s.id) return true
        taken.set(c.id, c)
        return false
      }),
    }))
    return { ...s, groups, total: s.total - (s.groups.flatMap((g) => g.chats).length - groups.flatMap((g) => g.chats).length) }
  })
  return {
    ...view,
    sections: sections.map((s) => {
      const arriving = [...taken.values()].filter((c) => moved.get(c.id) === s.id)
      if (!arriving.length || s.copies) return s
      const [first, ...rest] = s.groups.length ? s.groups : [{ chats: [] }]
      return { ...s, total: s.total + arriving.length, groups: [{ ...first, chats: [...arriving, ...first.chats] }, ...rest] }
    }),
  }
}
