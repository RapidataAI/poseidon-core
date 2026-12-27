import { useSyncExternalStore } from 'react'
import { persistedStore } from '@/lib/storage'

export interface SplitChat {
  id: string
  label: string
  collapsed?: boolean
}

// Docked panes beside the routed one — 4 conversations on screen at the cap.
export const MAX_SIDE_CHATS = 3

// Below this width two live conversations don't fit legibly, so split UI hides.
export const CHAT_SPLIT_MIN_WIDTH = 1024

function sanitize(v: unknown): SplitChat | null {
  if (!v || typeof v !== 'object') return null
  const { id, label, collapsed } = v as { id?: unknown; label?: unknown; collapsed?: unknown }
  if (typeof id !== 'string' || id === '') return null
  return {
    id,
    label: typeof label === 'string' ? label : '',
    ...(collapsed === true ? { collapsed: true as const } : {}),
  }
}

const store = persistedStore<SplitChat[]>('chatSplit', {
  parse: (raw) => {
    if (!raw) return []
    try {
      const v = JSON.parse(raw) as unknown
      // The slot used to be a single object; read it back as a one-pane list.
      const arr = Array.isArray(v) ? v : [v]
      const seen = new Set<string>()
      const out: SplitChat[] = []
      for (const item of arr) {
        const sc = sanitize(item)
        if (sc && !seen.has(sc.id)) {
          seen.add(sc.id)
          out.push(sc)
        }
      }
      return out.slice(0, MAX_SIDE_CHATS)
    } catch {
      return []
    }
  },
  serialize: JSON.stringify,
  removeWhen: (v) => v.length === 0,
})

// Docks a chat at clamped position `at`, moving if present and evicting the last pane at cap.
export function insertSideChat(id: string, label: string, at: number): void {
  const snapshot = store.get()
  const existing = snapshot.find((t) => t.id === id)
  const entry: SplitChat = { id, label: label || existing?.label || '' }
  let base = snapshot.filter((t) => t.id !== id)
  if (!existing && base.length >= MAX_SIDE_CHATS) base = base.slice(0, MAX_SIDE_CHATS - 1)
  const clamped = Math.min(Math.max(at, 0), base.length)
  store.set([...base.slice(0, clamped), entry, ...base.slice(clamped)])
}

export function openToSide(id: string, label: string): void {
  const snapshot = store.get()
  const existing = snapshot.find((t) => t.id === id)
  if (existing) {
    if (existing.label === label && !existing.collapsed) return
    store.set(snapshot.map((t) => (t.id === id ? { id, label: label || t.label } : t)))
    return
  }
  insertSideChat(id, label, snapshot.length)
}

export function replaceSideChat(id: string, next: { id: string; label: string }): void {
  const snapshot = store.get()
  if (!snapshot.some((t) => t.id === id)) return
  const base = snapshot.filter((t) => t.id === id || t.id !== next.id)
  store.set(base.map((t) => (t.id === id ? { id: next.id, label: next.label } : t)))
}

export function closeSplit(id: string): void {
  const snapshot = store.get()
  if (!snapshot.some((t) => t.id === id)) return
  store.set(snapshot.filter((t) => t.id !== id))
}

export function toggleSplitCollapsed(id: string): void {
  const snapshot = store.get()
  if (!snapshot.some((t) => t.id === id)) return
  store.set(
    snapshot.map((t) =>
      t.id === id ? (t.collapsed ? { id: t.id, label: t.label } : { ...t, collapsed: true }) : t,
    ),
  )
}

export function useSplitChats(): SplitChat[] {
  return store.use()
}

// --- Chat drag channel -------------------------------------------------------
// The chat in flight during a native drag, published by the drag sources (the
// sidebar rows) so the chat stage can raise its drop zones and
// read the payload on drop. A module store rather than dataTransfer because
// dragover events can't read data, only types — and the sources are all ours.

let draggedChat: { id: string; label: string } | null = null
const dragListeners = new Set<() => void>()

export function startChatDrag(id: string, label: string): void {
  draggedChat = { id, label }
  for (const l of dragListeners) l()
}

export function endChatDrag(): void {
  if (!draggedChat) return
  draggedChat = null
  for (const l of dragListeners) l()
}

function subscribeDrag(cb: () => void): () => void {
  dragListeners.add(cb)
  return () => {
    dragListeners.delete(cb)
  }
}

export function useChatDrag(): { id: string; label: string } | null {
  return useSyncExternalStore(subscribeDrag, () => draggedChat)
}
