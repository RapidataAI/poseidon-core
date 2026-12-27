import { useCallback, useSyncExternalStore } from 'react'

// Per-signed-in-user set of inbox item keys the user has already acknowledged.
// It drives whether the Inbox tab badge grabs attention: an item is "unseen"
// until the user opens /inbox while it's present. Persisted to localStorage so
// the calm/alert state survives reloads, keyed per user id (per-device — no
// backend involved). Held in a module cache with a listener set so the nav
// badge and the Inbox page share one reactive source: acknowledging on the page
// must calm the badge without a reload. Each snapshot is replaced, never
// mutated, so useSyncExternalStore observes a new reference only on real change.

const PREFIX = 'poseidon:inbox-seen:'
const EMPTY: ReadonlySet<string> = new Set()

const snapshots = new Map<string, ReadonlySet<string>>()
const listeners = new Set<() => void>()

function storageKey(userId: string): string {
  return `${PREFIX}${userId}`
}

function read(email: string): ReadonlySet<string> {
  const cached = snapshots.get(email)
  if (cached) return cached
  let set: ReadonlySet<string> = EMPTY
  try {
    const raw = localStorage.getItem(storageKey(email))
    if (raw) set = new Set(JSON.parse(raw) as string[])
  } catch {
    // Corrupt or blocked storage: treat as nothing-seen.
  }
  snapshots.set(email, set)
  return set
}

// mark folds `keys` into the acknowledged set, persisting and notifying only when
// the set actually grows — so re-running it with the same items (every inbox poll
// while the page is open) is a cheap no-op that can't loop.
function mark(email: string, keys: string[]): void {
  const cur = read(email)
  const next = new Set(cur)
  for (const k of keys) next.add(k)
  if (next.size === cur.size) return
  snapshots.set(email, next)
  try {
    localStorage.setItem(storageKey(email), JSON.stringify([...next]))
  } catch {
    // Best-effort persistence; the in-memory snapshot still drives this session.
  }
  for (const l of listeners) l()
}

function subscribe(cb: () => void): () => void {
  listeners.add(cb)
  return () => {
    listeners.delete(cb)
  }
}

// useInboxSeen exposes the acknowledged-key set for `userId` (empty until a user
// is known) and a stable markSeen to acknowledge the currently-present items.
export function useInboxSeen(userId: string | undefined): {
  seen: ReadonlySet<string>
  markSeen: (keys: string[]) => void
} {
  const seen = useSyncExternalStore(
    subscribe,
    () => (userId ? read(userId) : EMPTY),
    () => EMPTY,
  )
  const markSeen = useCallback(
    (keys: string[]) => {
      if (userId) mark(userId, keys)
    },
    [userId],
  )
  return { seen, markSeen }
}
