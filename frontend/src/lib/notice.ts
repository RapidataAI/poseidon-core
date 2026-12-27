import { useSyncExternalStore } from 'react'

export const NOTICE_MS = 10_000

// A Notice says in the undo card what a finished action made, with a link to it, or why it failed
// (docs/design/undo.md). A failed one stays until dismissed.
export interface Notice {
  seq: number
  label: string
  link?: { href: string; label: string }
  error?: string
}

let notices: Notice[] = []
let seq = 0
const listeners = new Set<() => void>()

function set(next: Notice[]) {
  notices = next
  for (const l of listeners) l()
}

// notify shows n and returns what takes it away again.
export function notify(n: Omit<Notice, 'seq'>): () => void {
  const mine = ++seq
  set([...notices, { ...n, seq: mine }])
  return () => dropNotice(mine)
}

export function dropNotice(seqNo: number) {
  set(notices.filter((n) => n.seq !== seqNo))
}

export function useNotices(): Notice[] {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l)
      return () => {
        listeners.delete(l)
      }
    },
    () => notices,
  )
}
