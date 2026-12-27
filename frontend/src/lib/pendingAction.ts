import { useEffect, useState, useSyncExternalStore, type PointerEvent as ReactPointerEvent } from 'react'
import { ApiError } from '@/api/client'
import { notify } from '@/lib/notice'

// An undoable action shows on screen at once and reaches the server only after UNDO_MS, so Undo just
// drops it (docs/design/undo.md). The timers live here: leaving the page must not cancel an action.
export const UNDO_MS = 5000

export interface PendingAction {
  seq: number
  // Which screens read ids: each kind's consumers draw those ids as already done.
  kind: string
  ids: Set<string>
  label: string
}

interface Entry extends PendingAction {
  commit: () => unknown
  onUndo?: () => void
  timer?: ReturnType<typeof setTimeout>
  // When the window closes; Infinity while paused.
  deadline: number
  // What was left of the window when it was last armed or paused.
  left: number
}

interface Snapshot {
  open: Entry[]
  // Committed actions whose request has not settled; screens keep drawing them as done meanwhile.
  settling: Entry[]
  paused: boolean
  byKind: Map<string, Set<string>>
  // Only the ids still inside their window: Undo can no longer drop a settling one.
  openByKind: Map<string, Set<string>>
}

let snap: Snapshot = { open: [], settling: [], paused: false, byKind: new Map(), openByKind: new Map() }
let seq = 0
const listeners = new Set<() => void>()
const none = new Set<string>()

function groupIdsByKind(entries: Entry[]): Map<string, Set<string>> {
  const byKind = new Map<string, Set<string>>()
  for (const p of entries) {
    const ids = byKind.get(p.kind) ?? new Set<string>()
    for (const id of p.ids) ids.add(id)
    byKind.set(p.kind, ids)
  }
  return byKind
}

function set(next: Omit<Snapshot, 'byKind' | 'openByKind'>) {
  snap = { ...next, byKind: groupIdsByKind([...next.open, ...next.settling]), openByKind: groupIdsByKind(next.open) }
  for (const l of listeners) l()
}

function arm(e: Entry, ms: number) {
  clearTimeout(e.timer)
  e.timer = setTimeout(() => commit(e.seq), ms)
  e.deadline = Date.now() + ms
  e.left = ms
}

// actLater draws ids under kind as done now and runs commit after UNDO_MS, or onUndo if Undo drops it first.
// commit may return a promise; the ids stay drawn as done until it settles, so the row doesn't flicker back.
// A rejection shows in the undo card, so catch only an error the screen reports itself.
export function actLater(kind: string, ids: string[], label: string, commit: () => unknown, onUndo?: () => void) {
  const e: Entry = { seq: ++seq, kind, ids: new Set(ids), label, commit, onUndo, deadline: Infinity, left: UNDO_MS }
  if (!snap.paused) arm(e, UNDO_MS)
  if (typeof window !== 'undefined') window.addEventListener('pagehide', flushAction, { once: true })
  set({ ...snap, open: [...snap.open, e] })
}

// undoAction drops one open action: by seq, by an id it holds, or the newest. True when it dropped one.
export function undoAction(which?: { seq?: number; id?: string }): boolean {
  const e =
    which?.seq !== undefined
      ? snap.open.find((p) => p.seq === which.seq)
      : which?.id !== undefined
        ? snap.open.findLast((p) => p.ids.has(which.id!))
        : snap.open.at(-1)
  if (!e) return false
  clearTimeout(e.timer)
  set({ ...snap, open: snap.open.filter((p) => p !== e) })
  e.onUndo?.()
  return true
}

export function undoAll() {
  const dropped = snap.open
  for (const e of dropped) clearTimeout(e.timer)
  set({ ...snap, open: [] })
  for (const e of dropped) e.onUndo?.()
}

function commit(seqNo: number) {
  const e = snap.open.find((p) => p.seq === seqNo)
  if (!e) return
  clearTimeout(e.timer)
  set({ ...snap, open: snap.open.filter((p) => p !== e), settling: [...snap.settling, e] })
  const settled = () => set({ ...snap, settling: snap.settling.filter((s) => s !== e) })
  Promise.resolve()
    .then(e.commit)
    .catch((err: unknown) => {
      if (err instanceof ApiError && err.unauthenticated) return // the page is on its way to the login
      notify({ label: e.label, error: err instanceof Error ? err.message : String(err) })
    })
    .then(settled)
}

// flushAction commits every open action now.
export function flushAction() {
  for (const e of [...snap.open]) commit(e.seq)
}

const holders = new Set<symbol>()

// holdActions adds or drops holder; every window stays paused while any holder is left, so reading never loses one.
export function holdActions(holder: symbol, on: boolean) {
  if (on) holders.add(holder)
  else holders.delete(holder)
  const paused = holders.size > 0
  if (paused === snap.paused) return
  const now = Date.now()
  for (const e of snap.open) {
    if (paused) {
      clearTimeout(e.timer)
      e.left = Math.max(0, e.deadline - now)
      e.deadline = Infinity
    } else {
      arm(e, e.left)
    }
  }
  set({ ...snap, open: [...snap.open], paused })
}

function subscribe(l: () => void) {
  listeners.add(l)
  return () => {
    listeners.delete(l)
  }
}

// usePendingActions is what the undo toast offers, oldest first, and whether their windows are held.
export function usePendingActions(): { actions: PendingAction[]; paused: boolean } {
  const s = useSyncExternalStore(subscribe, () => snap)
  return { actions: s.open, paused: s.paused }
}

// usePendingIds is every id of kind the screen should already draw as done.
export function usePendingIds(kind: string): Set<string> {
  return useSyncExternalStore(subscribe, () => snap.byKind.get(kind) ?? none)
}

// useUndoableIds is the ids of kind still inside their undo window, the ones an Undo button can drop.
export function useUndoableIds(kind: string): Set<string> {
  return useSyncExternalStore(subscribe, () => snap.openByKind.get(kind) ?? none)
}

// usePendingKinds is every kind's pending ids at once, for a screen that reads kinds it learns at runtime.
export function usePendingKinds(): ReadonlyMap<string, Set<string>> {
  return useSyncExternalStore(subscribe, () => snap.byKind)
}

const inline = new Map<string, number>()
const inlineListeners = new Set<() => void>()
let inlineSnap: ReadonlySet<string> = new Set()
const claimKey = (kind: string, id: string) => `${kind}\n${id}`

// useInlineUndo says a mounted surface draws its own Undo for these ids of kind, so the corner toast leaves
// out an action once every id it holds is claimed.
export function useInlineUndo(kind: string, ids: readonly string[]) {
  const key = ids.map((id) => claimKey(kind, id)).join('\0')
  useEffect(() => {
    if (!key) return
    const ks = key.split('\0')
    const publish = () => {
      inlineSnap = new Set(inline.keys())
      for (const l of inlineListeners) l()
    }
    for (const k of ks) inline.set(k, (inline.get(k) ?? 0) + 1)
    publish()
    return () => {
      for (const k of ks) {
        const n = (inline.get(k) ?? 1) - 1
        if (n > 0) inline.set(k, n)
        else inline.delete(k)
      }
      publish()
    }
  }, [key])
}

// useToastActions is what the corner toast offers: every open action no mounted surface undoes inline.
export function useToastActions(): { actions: PendingAction[]; paused: boolean } {
  const { actions, paused } = usePendingActions()
  const claimed = useSyncExternalStore(
    (l) => {
      inlineListeners.add(l)
      return () => inlineListeners.delete(l)
    },
    () => inlineSnap,
  )
  if (claimed.size === 0) return { actions, paused }
  return { actions: actions.filter((a) => ![...a.ids].every((id) => claimed.has(claimKey(a.kind, id)))), paused }
}

// useHoldActions holds every window while on and the caller is mounted.
export function useHoldActions(on: boolean) {
  useEffect(() => {
    if (!on) return
    const holder = Symbol('hold')
    holdActions(holder, true)
    return () => holdActions(holder, false)
  }, [on])
}

const HOLD = 'data-undo-hold'

// useHoldWhileLooking holds every window while a mouse is over the element, or from a touch on it until the next
// touch outside every held surface; spread its props on the element.
export function useHoldWhileLooking() {
  const [holder] = useState(() => Symbol('look'))
  useEffect(() => {
    const away = (e: PointerEvent) => {
      if (!(e.target as Element | null)?.closest?.(`[${HOLD}]`)) holdActions(holder, false)
    }
    document.addEventListener('pointerdown', away)
    return () => {
      document.removeEventListener('pointerdown', away)
      holdActions(holder, false)
    }
  }, [holder])
  const hold = (on: boolean) => holdActions(holder, on)
  return {
    [HOLD]: '',
    onPointerEnter: (e: ReactPointerEvent) => e.pointerType === 'mouse' && hold(true),
    onPointerLeave: (e: ReactPointerEvent) => e.pointerType === 'mouse' && hold(false),
    onPointerDown: (e: ReactPointerEvent) => e.pointerType !== 'mouse' && hold(true),
  }
}
