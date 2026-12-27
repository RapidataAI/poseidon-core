import type { Chat, ChatTarget, Message, Session } from '@/api/types'
import { word } from '@/lib/wording'

// ChatHostGone says why a chat can no longer take turns: it was deleted, which
// tore its host down, or retention reaped a host left idle. Transcript survives.
export type ChatHostGone = 'deleted' | 'reaped'

// SPAWN_GRACE_MS is how long a new chat's vessel may 404 while the gateway still creates it.
export const SPAWN_GRACE_MS = 60_000

// spawning is a chat opened so recently that its vessel may not exist yet (Restore, Graduate).
export function spawning(chat: Chat | undefined, now = Date.now()): boolean {
  return !!chat && !chat.archived && now - Date.parse(chat.createdAt) < SPAWN_GRACE_MS
}

// chatHostGone is why chat can no longer take turns; vesselMissing is a settled 404 for its vessel.
export function chatHostGone(chat: Chat | undefined, vesselMissing: boolean, now = Date.now()): ChatHostGone | undefined {
  if (chat?.archived) return 'deleted'
  return vesselMissing && !!chat?.vessel && !spawning(chat, now) ? 'reaped' : undefined
}

// goneLabel is a gone host's state where a live one shows its phase.
export function goneLabel(gone: ChatHostGone): string {
  return gone === 'deleted' ? 'Deleted' : word('gone.label')
}

// goneNotice explains a gone host; action is what a module offers the chat instead of a new one.
export function goneNotice(gone: ChatHostGone, action?: string): string {
  const what =
    gone === 'deleted'
      ? 'This chat was deleted, so its workspace was torn down — it can no longer receive messages.'
      : word('gone.notice')
  return action
    ? `${what} Use “${action}” above to continue this conversation in a new chat.`
    : `${what} The conversation stays here for reference; start a new chat to continue.`
}

// gonePlaceholder is the disabled composer's hint for a gone host.
export function gonePlaceholder(gone: ChatHostGone, action?: string): string {
  const what = gone === 'deleted' ? 'This chat was deleted' : word('gone.placeholder')
  return action ? `${what} — use “${action}” above to continue` : `${what} — start a new chat to continue`
}

// chatRouteId is the id a chat is deep-linked by in /chat/:chatId — the session
// the agent actually runs as, not the opaque chats.id UUID. An extra session uses
// its per-chat session key ("chat-…"); a dedicated chat uses its vessel name
// ("session-…"). Both are stable and unique per chat, so they round-trip a URL.
// A non-addressable transcript (a module's chat source, GitHub, CLI) has neither, so it
// falls back to the row id — there is no friendlier handle for it.
export function chatRouteId(chat: Chat): string {
  return chat.sessionKey || chat.vessel || chat.id
}

// chatTarget is what a turn action on the chat's vessel names it by.
export function chatTarget(chat: { id: string }): ChatTarget {
  return { chatId: chat.id }
}

// chatHost is the vessel whose live session describes this chat: its addressable
// vessel, else the display-only host a read-only imported transcript runs on.
export function chatHost(chat: Chat): string | undefined {
  return chat.vessel || chat.hostVessel
}

// findChatByRouteId resolves a /chat/:chatId param back to its chat.
export function findChatByRouteId(chats: Chat[], routeId: string): Chat | undefined {
  return chats.find((c) => chatRouteId(c) === routeId)
}

// chatRefMatches says whether an id held elsewhere — a tab, a docked pane —
// addresses this chat: its route id or the route's param.
export function chatRefMatches(
  id: string,
  chat: Chat | undefined,
  routeParam: string | undefined,
): boolean {
  if (routeParam && id === routeParam) return true
  return !!chat && id === chatRouteId(chat)
}

// runChatRouteId is the conversation a write-run was proposed in, as a
// /chat/:chatId param — the context a reviewer needs before approving a script.
// It mirrors chatRouteId's precedence deliberately: a run records the per-chat
// session key when its vessel hosts several chats, and only the vessel name
// otherwise, so the two must agree or a run would link to the wrong transcript.
export function runChatRouteId(run: { sessionKey?: string; vesselName: string }): string {
  return run.sessionKey || run.vesselName
}

// contextTokens is a turn's context-window fill: what was sent to the model,
// i.e. fresh input plus the cached prefix it read plus what it wrote to cache.
// Output tokens are what the turn *generated*, not part of the window, so they
// are tracked separately below.
export function contextTokens(m: Message): number {
  const u = m.usage
  if (!u) return 0
  return u.input + u.cacheRead + u.cacheCreation
}

// terminalHref is the browser terminal for this chat: it must land in *this* chat's tmux
// session, so a keyed chat passes its session key as ttyd's ?arg (vessel/poseidon-ttyd-attach.sh).
export function terminalHref(chat: Chat, session?: Session): string | undefined {
  if (!session?.url) return undefined
  const base = session.phase === 'Sleeping' || session.phase === 'Failed' ? `/sessions/${session.name}/` : session.url
  if (!chat.sessionKey) return base
  return base + (base.includes('?') ? '&' : '?') + 'arg=' + encodeURIComponent(chat.sessionKey)
}
