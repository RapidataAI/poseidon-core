import { ApiError } from '@/api/client'
import { useChat, useChatRows, useSession } from '@/api/hooks'
import type { Chat, Session } from '@/api/types'
import { revivalSpawning, useRevival } from '@/lib/revivals'
import { chatHost, chatHostGone, findChatByRouteId, spawning, type ChatHostGone } from '@/lib/chat'

// useResolvedChat turns a /chat/:id route id into the chat, its hosting session,
// and why that host is gone if it is — shared by every pane that shows a
// conversation, so all resolve identically.
export function useResolvedChat(routeId: string | undefined): {
  chat?: Chat
  session?: Session
  gone?: ChatHostGone
  denied: boolean
  loading: boolean
} {
  const chats = useChatRows()
  const fromList = routeId ? findChatByRouteId(chats, routeId) : undefined
  // A chat no loaded sidebar holds (a teammate's link, a board card, a page past the sidebar's) is read
  // directly; the gateway answers no_access unless it is shared with the caller.
  const hydrated = useChat(!fromList && routeId ? routeId : undefined)
  const chat = fromList ?? hydrated.data
  // The chat's hosting vessel, read by name: never the full session feed, which a chat
  // neither needs nor may wait on. (Unconditional, before any early return: Rules of Hooks.)
  const host = chat ? chatHost(chat) : undefined
  // A vessel asked back 404s until the gateway recreates it, however old its chat is.
  const reviving = revivalSpawning(useRevival(host))
  const direct = useSession(host, { spawning: spawning(chat) || reviving })
  // Only a settled 404 proves the vessel is gone: a 5xx or an offline gateway is
  // a fetch that may yet succeed, and a Sleeping vessel still answers with its CR.
  const missing = direct.error instanceof ApiError && direct.error.status === 404
  const gone = chatHostGone(chat, missing && !reviving)
  // A gone or not yet recreated host has no session: the query keeps its last copy past the 404.
  const session = gone || missing ? undefined : direct.data
  const denied = hydrated.error instanceof ApiError && hydrated.error.noAccess
  return {
    chat,
    session,
    gone,
    denied,
    loading: hydrated.isLoading,
  }
}
