import { useSyncExternalStore } from 'react'
import type { PendingImage } from '@/lib/composerImages'

// A starting chat is one the new-chat composer sent before the gateway created
// its vessel: the page opens on it at once, under a route id of its own, and
// hands over to the real chat (or back to the composer) when the POST settles.
export interface StartingChat {
  id: string
  prompt: string
  // The composer's uploaded attachments; their previewUrls stay alive so a
  // failed start can hand them back to the composer as they were.
  staged: PendingImage[]
  startedAt: number
  status: 'starting' | 'started' | 'failed'
  // Set once started: where the chat lives now, or '' when the gateway has no row for it.
  routeId?: string
  error?: string
  // The credential the failure asked for, so the composer opens that dialog.
  slot?: string
}

const PREFIX = 'starting-'

let entries: StartingChat[] = []
const listeners = new Set<() => void>()

function subscribe(fn: () => void) {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

function snapshot() {
  return entries
}

function set(next: StartingChat[]) {
  entries = next
  listeners.forEach((fn) => fn())
}

function patch(id: string, fields: Partial<StartingChat>) {
  set(entries.map((e) => (e.id === id ? { ...e, ...fields } : e)))
}

function revoke(e: StartingChat) {
  e.staged.forEach((im) => im.previewUrl && URL.revokeObjectURL(im.previewUrl))
}

export function isStartingRoute(routeId: string | undefined): boolean {
  return !!routeId?.startsWith(PREFIX)
}

// beginStart records a chat the composer just sent and returns its route id. A
// chat that already handed over is forgotten here rather than when it did, so the
// page it was routed on never renders without its entry.
export function beginStart(prompt: string, staged: PendingImage[]): string {
  const id = PREFIX + (crypto.randomUUID?.() ?? Math.random().toString(36).slice(2))
  entries.filter((e) => e.status === 'started').forEach(revoke)
  set([
    ...entries.filter((e) => e.status !== 'started'),
    { id, prompt, staged, startedAt: Date.now(), status: 'starting' },
  ])
  return id
}

export function settleStart(id: string, routeId: string | undefined) {
  patch(id, { status: 'started', routeId: routeId ?? '' })
}

export function failStart(id: string, failure: { error: string; slot?: string }) {
  patch(id, { status: 'failed', ...failure })
}

// dropStart forgets a failed start once the composer has taken its prompt back.
export function dropStart(id: string) {
  set(entries.filter((e) => e.id !== id))
}

export function useStartingChat(routeId: string | undefined): StartingChat | undefined {
  const all = useSyncExternalStore(subscribe, snapshot, snapshot)
  return isStartingRoute(routeId) ? all.find((e) => e.id === routeId) : undefined
}

// useFailedStart is the oldest start the composer has yet to take back.
export function useFailedStart(): StartingChat | undefined {
  return useSyncExternalStore(subscribe, snapshot, snapshot).find((e) => e.status === 'failed')
}
