import { useMemo, useSyncExternalStore } from 'react'
import type { QueryClient } from '@tanstack/react-query'
import { ApiError } from '@/api/client'
import { fetchLatestMessages, qk, sendPrompt } from '@/api/hooks'
import type { PromptImage } from '@/api/types'
import { LS_PREFIX, ls } from '@/lib/storage'

// The outbox is the durable send queue behind the composer: a submitted message
// is rendered optimistically and persisted to localStorage, then delivered by a
// background drain with bounded retries. The gateway is not always there — it
// restarts, an ingress hiccups, a laptop sleeps — and the old path awaited the
// POST and silently dropped the echo on failure, so a message typed at the wrong
// second vanished with nothing to retry from. Surviving a reload is why the queue
// is persisted rather than component state: the tab is the only place the text
// exists until the gateway has it.
//
// Two properties are load-bearing:
//
//   - **Order per chat.** Only the oldest undelivered entry of a chat is ever in
//     flight, and a permanently-failed one blocks the rest until the human
//     retries or discards it — the same ordering the gateway's own prompt queue
//     preserves. Delivering #2 while #1 is stuck would reorder the conversation.
//   - **At-most-once, best effort.** A retry after an ambiguous failure (the
//     gateway died between enqueueing the prompt and answering us) could deliver
//     the prompt twice, so a retry first looks for the durable twin in the
//     transcript and drops the entry if it finds one.

export type OutboxStatus = 'queued' | 'sending' | 'sent' | 'failed'

export interface OutboxEntry {
  id: string
  // chatId is the chat's id: the transcript row and, with vessel, the delivery target.
  chatId: string
  vessel: string
  text: string
  images: PromptImage[]
  // The transcript's highest seq when this was typed. The delivered-twin checks
  // only look after that boundary, so re-sending the same words later can't be
  // mistaken for the earlier turn.
  sinceSeq: number
  createdAt: number
  sentAt?: number
  attempts: number
  status: OutboxStatus
  nextAttemptAt: number
  // Which tab is attempting this entry, and since when. A claim older than
  // CLAIM_TTL_MS belonged to a tab that was closed mid-flight, so it is taken
  // over rather than stranding the message.
  claimedBy?: string
  claimedAt?: number
  // Why the last attempt failed, rendered on the bubble once we stop retrying.
  error?: string
}

const KEY = 'outbox'
export const MAX_ATTEMPTS = 5
const BACKOFF_MS = [1_000, 2_000, 4_000, 8_000, 15_000]
const CLAIM_TTL_MS = 120_000
// A delivered entry is kept only long enough for the transcript poll to show the
// persisted message, so the bubble doesn't blink out and back in.
export const SENT_TTL_MS = 60_000
// A day-old undelivered message is not worth sending into a conversation that
// has moved on; it is dropped rather than resurrected.
const MAX_AGE_MS = 24 * 60 * 60 * 1000
const MAX_ENTRIES = 100
const TAB_ID = newId()

let entries: OutboxEntry[] = []
const listeners = new Set<() => void>()
// Composer objectURLs, by entry id. Deliberately not persisted — an objectURL
// dies with its document, so an entry restored after a reload renders its
// attachments as filename chips instead of thumbnails.
const previews = new Map<string, string[]>()
const inflight = new Map<string, AbortController>()
let timer: ReturnType<typeof setTimeout> | null = null
let draining = false
let started = false
let queryClient: QueryClient | null = null

function newId(): string {
  if (typeof crypto !== 'undefined' && crypto.randomUUID) return crypto.randomUUID()
  return `${Date.now()}-${Math.random().toString(36).slice(2)}`
}

// --- persistence -----------------------------------------------------------

const STATUSES: OutboxStatus[] = ['queued', 'sending', 'sent', 'failed']

// load reads the queue back, tolerating anything that isn't the current shape
// (a hand-edited value, an older field set) by dropping just that entry — a
// malformed queue must not take the composer down with it.
function load(): OutboxEntry[] {
  try {
    const raw = ls.get(KEY)
    if (!raw) return []
    const parsed = JSON.parse(raw) as unknown
    if (!Array.isArray(parsed)) return []
    return parsed.filter(isEntry)
  } catch {
    return []
  }
}

function isEntry(v: unknown): v is OutboxEntry {
  if (!v || typeof v !== 'object') return false
  const e = v as Partial<OutboxEntry>
  return (
    typeof e.id === 'string' &&
    typeof e.chatId === 'string' &&
    typeof e.vessel === 'string' &&
    typeof e.text === 'string' &&
    Array.isArray(e.images) &&
    typeof e.createdAt === 'number' &&
    typeof e.attempts === 'number' &&
    typeof e.sinceSeq === 'number' &&
    typeof e.nextAttemptAt === 'number' &&
    STATUSES.includes(e.status as OutboxStatus)
  )
}

function prune(list: OutboxEntry[]): OutboxEntry[] {
  const now = Date.now()
  return list
    .filter((e) => {
      if (now - e.createdAt > MAX_AGE_MS) return false
      if (e.status === 'sent') return now - (e.sentAt ?? e.createdAt) < SENT_TTL_MS
      return true
    })
    .map((e) =>
      e.status === 'sending' && !inflight.has(e.id) && now - (e.claimedAt ?? 0) > CLAIM_TTL_MS
        ? { ...e, status: 'queued' as const, claimedBy: undefined, claimedAt: undefined }
        : e,
    )
    .slice(-MAX_ENTRIES)
}

// mutate is the only writer. It re-reads storage first so a second dashboard tab
// working the same queue can't have its change clobbered by a stale in-memory
// copy (localStorage offers no compare-and-swap; the drain lock below is what
// keeps two tabs from sending the same entry).
function mutate(fn: (current: OutboxEntry[]) => OutboxEntry[]): void {
  entries = fn(load())
  ls.set(KEY, JSON.stringify(entries))
  emit()
}

function patch(id: string, fields: Partial<OutboxEntry>): void {
  mutate((cur) => cur.map((e) => (e.id === id ? { ...e, ...fields } : e)))
}

function drop(ids: string[]): void {
  const gone = new Set(ids)
  mutate((cur) => cur.filter((e) => !gone.has(e.id)))
  ids.forEach(releasePreviews)
}

function emit(): void {
  listeners.forEach((l) => l())
}

function releasePreviews(id: string): void {
  previews.get(id)?.forEach((url) => URL.revokeObjectURL(url))
  previews.delete(id)
}

entries = load()

// --- store ----------------------------------------------------------------

function subscribe(listener: () => void): () => void {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

function snapshot(): OutboxEntry[] {
  return entries
}

// useOutbox subscribes to the queue, optionally narrowed to one chat. Entries
// come back in the order they were typed, which is the order they are sent.
export function useOutbox(chatId?: string): OutboxEntry[] {
  const all = useSyncExternalStore(subscribe, snapshot, snapshot)
  return useMemo(() => (chatId ? all.filter((e) => e.chatId === chatId) : all), [all, chatId])
}

// useUnsentChatIds is the sidebar's view of the queue: the chats holding a
// message we gave up on. A failure the user has to open the chat to discover is
// the same silent loss this queue exists to prevent.
export function useUnsentChatIds(): Set<string> {
  const all = useOutbox()
  return useMemo(
    () => new Set(all.filter((e) => e.status === 'failed').map((e) => e.chatId)),
    [all],
  )
}

export function previewsFor(id: string): string[] {
  return previews.get(id) ?? []
}

// --- public actions -------------------------------------------------------

// enqueueSend stages a composed message and returns immediately — the caller
// renders it optimistically and the drain delivers it.
export function enqueueSend(input: {
  chatId: string
  vessel: string
  text: string
  images: PromptImage[]
  // Composer objectURLs for the optimistic thumbnails; ownership moves here.
  previews: string[]
  sinceSeq: number
}): void {
  const id = newId()
  if (input.previews.length) previews.set(id, input.previews)
  const now = Date.now()
  mutate((cur) => [
    ...cur,
    {
      id,
      chatId: input.chatId,
      vessel: input.vessel,
      text: input.text,
      images: input.images,
      sinceSeq: input.sinceSeq,
      createdAt: now,
      attempts: 0,
      status: 'queued',
      nextAttemptAt: now,
    },
  ])
  schedule()
}

// retryEntry is the "try again" button: a fresh attempt budget, sent now.
export function retryEntry(id: string): void {
  patch(id, { status: 'queued', attempts: 0, nextAttemptAt: Date.now(), error: undefined })
  schedule()
}

// discardEntry throws a message away — also how the user unblocks the rest of a
// chat's queue after deciding one failed message isn't worth re-sending.
export function discardEntry(id: string): void {
  inflight.get(id)?.abort()
  drop([id])
  schedule()
}

// markDelivered drops entries whose persisted twin has arrived in the transcript
// — the point at which the optimistic bubble is replaced by the real message.
export function markDelivered(ids: string[]): void {
  if (ids.length) drop(ids)
}

// cancelChat abandons everything still undelivered for a chat: the Stop button,
// where the gateway drops its own queued prompts too, so ours must go with them.
// Already-delivered entries stay — their transcript rows exist and will surface.
export function cancelChat(chatId: string): void {
  const doomed = entries.filter((e) => e.chatId === chatId && e.status !== 'sent')
  doomed.forEach((e) => inflight.get(e.id)?.abort())
  drop(doomed.map((e) => e.id))
  schedule()
}

// startOutbox resumes the queue for this page: anything left over from the last
// visit is picked back up, and the drain is re-armed whenever the network or the
// tab comes back. Called once, from the app entry point, so a message queued in
// a chat the user then navigates away from still goes out.
export function startOutbox(qc: QueryClient): void {
  queryClient = qc
  if (started) return
  started = true
  mutate((cur) => prune(cur))
  window.addEventListener('storage', (e) => {
    if (e.key !== LS_PREFIX + KEY) return
    entries = prune(load())
    emit()
    schedule()
  })
  // Regaining the network invalidates the backoff we were waiting out: the
  // reason for it is gone, so retry now instead of finishing the sleep.
  window.addEventListener('online', () => {
    mutate((cur) => cur.map((e) => (e.status === 'queued' ? { ...e, nextAttemptAt: Date.now() } : e)))
    schedule()
  })
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) schedule()
  })
  schedule()
}

// --- drain ----------------------------------------------------------------

// heads is the one entry per chat that may be sent next: the oldest that hasn't
// been delivered. Everything behind it waits, so a chat's messages arrive in the
// order they were typed even across a failure.
function heads(list: OutboxEntry[]): OutboxEntry[] {
  const byChat = new Map<string, OutboxEntry>()
  for (const e of [...list].sort((a, b) => a.createdAt - b.createdAt)) {
    if (e.status === 'sent') continue
    if (!byChat.has(e.chatId)) byChat.set(e.chatId, e)
  }
  return [...byChat.values()]
}

function claimedElsewhere(e: OutboxEntry, now: number): boolean {
  return e.claimedBy !== undefined && e.claimedBy !== TAB_ID && now - (e.claimedAt ?? 0) < CLAIM_TTL_MS
}

function schedule(): void {
  if (timer !== null) {
    clearTimeout(timer)
    timer = null
  }
  const due = heads(entries)
    .filter((e) => e.status === 'queued')
    .reduce<number | null>((acc, e) => (acc === null ? e.nextAttemptAt : Math.min(acc, e.nextAttemptAt)), null)
  if (due === null) return
  timer = setTimeout(() => {
    timer = null
    void drain()
  }, Math.max(0, due - Date.now()))
}

// withDrainLock serializes draining across every open dashboard tab, so two tabs
// sharing this queue can't both deliver the same message. Web Locks is the only
// primitive that actually gives that (localStorage has no CAS); where it is
// missing, the per-entry claim below narrows the race to the write window.
async function withDrainLock(fn: () => Promise<void>): Promise<void> {
  const locks = typeof navigator !== 'undefined' ? navigator.locks : undefined
  if (!locks) return fn()
  return locks.request('poseidon-outbox-drain', fn)
}

async function drain(): Promise<void> {
  if (draining) return
  draining = true
  try {
    await withDrainLock(async () => {
      entries = prune(load())
      const now = Date.now()
      const ready = heads(entries).filter(
        (e) => e.status === 'queued' && e.nextAttemptAt <= now && !claimedElsewhere(e, now),
      )
      // Concurrent across chats, serial within one (only heads are ready).
      await Promise.all(ready.map(attempt))
    })
  } finally {
    draining = false
    schedule()
  }
}

async function attempt(e: OutboxEntry): Promise<void> {
  patch(e.id, { status: 'sending', claimedBy: TAB_ID, claimedAt: Date.now() })
  if (e.attempts > 0 && (await alreadyDelivered(e))) {
    drop([e.id])
    return
  }
  const ac = new AbortController()
  inflight.set(e.id, ac)
  try {
    await sendPrompt({
      vessel: e.vessel,
      prompt: e.text,
      chatId: e.chatId,
      images: e.images,
      signal: ac.signal,
    })
    patch(e.id, {
      status: 'sent',
      sentAt: Date.now(),
      error: undefined,
      claimedBy: undefined,
      claimedAt: undefined,
    })
    void queryClient?.invalidateQueries({ queryKey: qk.messages(e.chatId) })
    void queryClient?.invalidateQueries({ queryKey: qk.sessions })
    void queryClient?.invalidateQueries({ queryKey: qk.chats })
  } catch (err) {
    // An abort is discardEntry/cancelChat having already dropped this entry.
    if (ac.signal.aborted) return
    const attempts = e.attempts + 1
    const done = attempts >= MAX_ATTEMPTS || !retryable(err)
    patch(e.id, {
      status: done ? 'failed' : 'queued',
      attempts,
      error: describe(err),
      nextAttemptAt: done ? 0 : Date.now() + BACKOFF_MS[Math.min(attempts, BACKOFF_MS.length) - 1],
      claimedBy: undefined,
      claimedAt: undefined,
    })
  } finally {
    inflight.delete(e.id)
  }
}

// alreadyDelivered asks the transcript whether a previous attempt landed after
// all — the gateway enqueues the prompt and persists the message before it
// answers, so a lost response leaves a durable twin behind. Two identical
// prompts staged back-to-back share a boundary, so match by count: only as many
// as there are twins can have landed, and the earliest-typed ones did. An
// unanswerable check (the gateway is still down) is a "no": the send below will
// fail the same way and nothing is delivered twice.
async function alreadyDelivered(e: OutboxEntry): Promise<boolean> {
  try {
    const messages = await fetchLatestMessages(e.chatId)
    const twins = messages.filter(
      (m) => m.role === 'user' && !m.origin && m.seq > e.sinceSeq && m.text === e.text,
    ).length
    if (twins === 0) return false
    const ahead = entries.filter(
      (o) =>
        o.chatId === e.chatId && o.text === e.text && o.sinceSeq === e.sinceSeq && o.createdAt < e.createdAt,
    ).length
    return twins > ahead
  } catch {
    return false
  }
}

// retryable separates "Poseidon isn't answering" from "Poseidon answered no".
// A fetch that never produced a response is the case this queue exists for; a
// 4xx is the request itself being wrong and will be wrong again. The exception
// is a 503 chat_unavailable — that deployment has no chat backend to reach.
function retryable(err: unknown): boolean {
  if (err instanceof ApiError) {
    if (err.code === 'chat_unavailable') return false
    return err.status >= 500 || err.status === 408 || err.status === 425 || err.status === 429
  }
  return true
}

function describe(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 401 || err.status === 403) return 'your sign-in expired — reload the page'
    if (err.status === 404) return 'this session no longer exists'
    return err.message
  }
  return 'Poseidon is unreachable'
}
