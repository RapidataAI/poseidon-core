import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { request } from '@/api/client'
import { invalidateLive } from '@/api/hooks'
import type { Chat } from '@/api/types'
import { beginRevival } from '@/lib/revivals'
import type { ChatHostGone } from '@/lib/chat'
import type { ChatAgent } from '@/lib/providers'
import type { ChatSlotProps } from '@/modules/types'
import type { RestoredChat, TranscriptStatus } from './types'
import { word } from '@/lib/wording'

export const qk = {
  status: (chatId: string) => ['transcripts', chatId] as const,
}

// useTranscriptStatus asks only for a chat useRestorable could offer. A just-deleted chat's vessel
// still exists until its teardown finishes, so a pending snapshot is asked again.
export function useTranscriptStatus(chatId: string, enabled: boolean) {
  return useQuery({
    queryKey: qk.status(chatId),
    queryFn: () => request<TranscriptStatus>(`/api/transcripts/chats/${encodeURIComponent(chatId)}`),
    enabled,
    retry: false,
    refetchInterval: (query) => {
      return query.state.data?.pending ? STATUS_POLL_MS : false
    },
  })
}

export const STATUS_POLL_MS = 2000

// useRestoreChat refreshes what the old and the new chat show: the old one's offer, and the chats and sessions the
// new one is resolved from. A chat restored in place is both: its session query stopped at a 404, so only a refetch
// shows its vessel again, also after a refusal because it is already back.
export function useRestoreChat() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (chatId: string) =>
      request<RestoredChat>(`/api/transcripts/chats/${encodeURIComponent(chatId)}/restore`, { method: 'POST' }),
    onSuccess: (res) => beginRevival(res.vessel),
    onSettled: (_res, _err, chatId) => {
      invalidateLive(qc)
      void qc.invalidateQueries({ queryKey: ['session'] })
      void qc.invalidateQueries({ queryKey: qk.status(chatId) })
      void qc.invalidateQueries({ queryKey: ['chat'] })
    },
  })
}

export const FORK = 'Fork into my session'

// restoreLabel: the author restores their own chat; anyone else forks it.
export const restoreLabel = (chat: Chat) => (chat.ownerEmail ? FORK : word('restore.action'))

// useRestorable is the chat's restore status when the reader can start a vessel of their own from it:
// any chat once its host is gone, deleted or reaped, or one they may only view, as long as the
// gateway can restore its snapshot or its messages. Anyone who may prompt a live chat forks it in place.
export function useRestorable(chat: Chat, gone?: ChatHostGone) {
  const status = useTranscriptStatus(chat.id, !!gone || !!chat.viewOnly)
  return (gone || chat.viewOnly) && status.data?.restorable ? status.data : null
}

// useRestoreAction names Restore or Fork to core's gone-chat notices.
export function useRestoreAction({ chat, gone }: ChatSlotProps): string | undefined {
  return useRestorable(chat, gone) ? restoreLabel(chat) : undefined
}

// useGoneAgent names to core the agent a gone chat ran on, from the same status useRestorable reads.
export function useGoneAgent({ chat, gone }: ChatSlotProps): ChatAgent | undefined {
  const agent = useTranscriptStatus(chat.id, !!gone).data?.agent
  return gone && agent ? { harness: agent.harness, model: agent.model, effort: agent.effort as ChatAgent['effort'] } : undefined
}
