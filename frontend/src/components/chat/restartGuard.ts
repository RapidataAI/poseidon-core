import { useState } from 'react'
import type { Chat, Session } from '@/api/types'
import { useChat } from '@/api/hooks'
import { chatRouteId } from '@/lib/chat'
import { actLater } from '@/lib/pendingAction'
import { isWaiting, isWorking } from '@/lib/sessions'

const RESTARTING = 'vessel-restart'

export interface VesselChat {
  id: string
  title: string
  state: 'working' | 'waiting' | 'idle'
  self: boolean
}

export interface RestartAsk {
  action: string
  // done labels the undo toast when no other chat is on the vessel.
  done: string
  detail: string
  run: () => void
}

// useVesselChats is every chat a restart of vessel stops, working ones first; hidden counts the
// vessel's sessions whose chat the viewer cannot list (a teammate's).
export function useVesselChats(vessel: string | undefined, session: Session | undefined, self?: Chat) {
  const selfId = self?.id
  // The vessel's other chats come with the chat itself, each one the viewer may open.
  const { data: detail } = useChat(vessel && self ? chatRouteId(self) : undefined)
  const on: { id: string; title?: string; preview?: string }[] = vessel && self ? [self, ...(detail?.siblings ?? [])] : []
  const ids = new Set(on.map((c) => c.id))
  const hidden = Object.keys(session?.chats ?? {}).filter((id) => !ids.has(id) && id !== selfId && id !== session?.chat).length
  const rank = { working: 0, waiting: 1, idle: 2 }
  const chats: VesselChat[] = on
    .map((c) => {
      const state: VesselChat['state'] = !session ? 'idle' : isWorking(session, c.id) ? 'working' : isWaiting(session, c.id) ? 'waiting' : 'idle'
      return { id: c.id, title: c.title || c.preview || 'Untitled chat', state, self: c.id === selfId }
    })
    .sort((a, b) => rank[a.state] - rank[b.state])
  return { chats, hidden }
}

// useRestartGuard is the one gate every restart of a vessel goes through: alone on it, the restart
// is undoable; with other chats on it, it asks first, naming them.
export function useRestartGuard(vessel: string | undefined, session: Session | undefined, self?: Chat) {
  const { chats, hidden } = useVesselChats(vessel, session, self)
  const [ask, setAsk] = useState<RestartAsk | null>(null)
  const others = chats.filter((c) => !c.self).length + hidden
  const request = (a: RestartAsk) => {
    if (!vessel) return
    if (others > 0) setAsk(a)
    else actLater(RESTARTING, [vessel], a.done, a.run)
  }
  return { vessel, ask, chats, hidden, others, request, cancel: () => setAsk(null) }
}

export type RestartGuard = ReturnType<typeof useRestartGuard>
