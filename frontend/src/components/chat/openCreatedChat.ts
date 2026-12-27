import type { useQueryClient } from '@tanstack/react-query'
import { qk } from '@/api/hooks'
import { request } from '@/api/client'
import type { Chat, CreatedChatOnVessel, SidebarResponse } from '@/api/types'

type QueryClient = ReturnType<typeof useQueryClient>

// openCreatedChat navigates to a chat just opened on an existing vessel, or home
// when the gateway has no row for it.
export async function openCreatedChat(created: CreatedChatOnVessel, qc: QueryClient, navigate: (to: string) => void) {
  const routeId = await createdChatRoute(created.chat || created.sessionKey || created.name, qc)
  navigate(routeId ? `/chat/${routeId}` : '/')
}

// createdChatRoute hydrates the new chat by its route id and tops every cached sidebar's Open with
// it, because the sidebar reads every Vessel CR server-side and is the slow part.
export async function createdChatRoute(routeId: string, qc: QueryClient): Promise<string | undefined> {
  let chat: Chat
  try {
    chat = await qc.fetchQuery({
      queryKey: qk.chat(routeId),
      queryFn: () => request<Chat>(`/api/chats/${encodeURIComponent(routeId)}`),
    })
  } catch {
    return undefined
  }
  for (const [key, cur] of qc.getQueriesData<SidebarResponse>({ queryKey: qk.sidebars })) {
    if (cur && !cur.sections.some((s) => s.groups.some((g) => g.chats.some((c) => c.id === chat.id))))
      qc.setQueryData<SidebarResponse>(key, topOfOpen(cur, chat))
  }
  return routeId
}

// topOfOpen puts chat first in the Open section, where a new chat lands until the sidebar refetches.
function topOfOpen(cur: SidebarResponse, chat: Chat): SidebarResponse {
  return {
    ...cur,
    sections: cur.sections.map((s) => {
      if (s.id !== 'open') return s
      const [first = { chats: [] }, ...rest] = s.groups
      return { ...s, total: s.total + 1, groups: [{ ...first, chats: [chat, ...first.chats] }, ...rest] }
    }),
  }
}
