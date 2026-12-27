import { useSyncExternalStore } from 'react'

// Chats the reader marked unread while looking at them. The open conversation
// skips its auto-acknowledge for a held chat until it is left, as in WhatsApp.

let held: ReadonlySet<string> = new Set()
const listeners = new Set<() => void>()

function set(next: ReadonlySet<string>): void {
  held = next
  for (const l of listeners) l()
}

export function holdUnread(chatId: string): void {
  if (!held.has(chatId)) set(new Set(held).add(chatId))
}

export function releaseUnread(chatId: string): void {
  if (!held.has(chatId)) return
  const next = new Set(held)
  next.delete(chatId)
  set(next)
}

export function isUnreadHeld(chatId: string): boolean {
  return held.has(chatId)
}

function subscribe(l: () => void): () => void {
  listeners.add(l)
  return () => listeners.delete(l)
}

export function useHeldUnread(): ReadonlySet<string> {
  return useSyncExternalStore(subscribe, () => held)
}
