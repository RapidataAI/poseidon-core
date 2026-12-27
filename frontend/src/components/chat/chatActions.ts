import { useCallback, useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import type { Chat, Message, Session } from '@/api/types'
import { useChatMessages, useCompact, useCompleteLater, useCreateChatOnVessel, useMachines, useRestart, useSetMachine } from '@/api/hooks'
import { machineLabel, sessionMachine, switchTargets } from '@/lib/machines'
import { chatTarget } from '@/lib/chat'
import { ls } from '@/lib/storage'
import { openCreatedChat } from './openCreatedChat'
import { useRestartGuard } from './restartGuard'

const NO_MESSAGES: Message[] = []

// Persists composer draft synchronously in the setter (never an effect) so chat switches never leak drafts.
export function useDraft(draftKey: string): [string, (value: string) => void] {
  const [state, setState] = useState(() => ({ key: draftKey, text: ls.get(draftKey) ?? '' }))
  const text = state.key === draftKey ? state.text : (ls.get(draftKey) ?? '')
  const setDraft = useCallback(
    (value: string) => {
      if (value) ls.set(draftKey, value)
      else ls.remove(draftKey)
      setState({ key: draftKey, text: value })
    },
    [draftKey],
  )
  return [text, setDraft]
}

// Reads the paginated message tail (never full history) for context usage charts and metrics.
export function useContextTurns(chatId: string) {
  const { data: transcript } = useChatMessages(chatId, { poll: false })
  const messages = transcript?.items ?? NO_MESSAGES
  const turns = messages.filter((m) => m.role === 'assistant' && m.usage)
  return { messages, turns, hasOlder: !!transcript?.hasOlder }
}

// Triggers compaction and clears the "queued" acknowledgement after 4s so later compactions stay clear.
export function useCompactAction(vessel: string | undefined, chat: { id: string; sessionKey?: string }) {
  const compact = useCompact()
  const timerRef = useRef<number | undefined>(undefined)
  useEffect(() => () => window.clearTimeout(timerRef.current), [])
  const run = () => {
    if (!vessel || compact.isPending) return
    compact.mutate(
      { vessel, ...chatTarget(chat) },
      {
        onSuccess: () => {
          window.clearTimeout(timerRef.current)
          timerRef.current = window.setTimeout(() => compact.reset(), 4000)
        },
      },
    )
  }
  return { run, pending: compact.isPending, queued: compact.isSuccess && !compact.isPending }
}

// Chat's own completion flag, independent of its work-state.
export function useCompleteChat(chat: Chat) {
  const completeLater = useCompleteLater()
  const completed = !!chat.completed
  const canComplete = !chat.ownerEmail
  const title = chat.title || chat.preview || 'this chat'
  const run = () => completeLater([chat.id], !completed, completed ? `Reopened “${title}”` : `Marked “${title}” done`)
  return { canComplete, completed, done: completed, label: completed ? 'Reopen chat' : 'Mark as done', run }
}

// Vessel-level controls; restarts affect every chat on the pod so they pass through guard.
export function useHostActions(chat: Chat, session?: Session) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const createChatOnVessel = useCreateChatOnVessel()
  const restart = useRestart()
  const machines = useMachines().data
  const setMachine = useSetMachine()
  const vessel = session?.name || chat.vessel
  const machine = sessionMachine(session)
  const guard = useRestartGuard(vessel, session, chat)
  return {
    vessel,
    guard,
    machineLabel: machineLabel(machines, machine),
    newChat: {
      pending: createChatOnVessel.isPending,
      run: () => {
        if (!vessel || createChatOnVessel.isPending) return
        createChatOnVessel.mutate({ vessel }, { onSuccess: (created) => void openCreatedChat(created, qc, navigate) })
      },
    },
    restart: {
      available: !!vessel && session?.phase !== 'Sleeping',
      pending: restart.isPending,
      run: () => {
        if (!vessel || restart.isPending) return
        guard.request({
          action: 'Restart pod',
          done: 'Restarted the pod',
          detail: 'A turn in flight stops; files under /data and every conversation survive.',
          run: () => restart.mutate(vessel),
        })
      },
    },
    restartAs: {
      targets: session ? switchTargets(machines, machine) : [],
      pending: setMachine.isPending,
      run: (target: string) => {
        if (!vessel || setMachine.isPending) return
        guard.request({
          action: `Restart as ${machineLabel(machines, target)}`,
          done: `Restarted as ${machineLabel(machines, target)}`,
          detail: 'Running processes stop; files under /data and every conversation survive.',
          run: () => setMachine.mutate({ name: vessel, machine: target }),
        })
      },
    },
  }
}
