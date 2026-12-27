import { useEffect, useState } from 'react'
import { RefreshCw } from 'lucide-react'

import { useRetitleChat } from '@/api/hooks'
import { cn } from '@/lib/utils'

// How long to wait for the new title: a slept vessel wakes before its pass can run.
export const RETITLE_WAIT_MS = 3 * 60_000

/**
 * Refresh button beside a chat's title: a quick model re-reads the conversation
 * and renames the chat. It spins until the shown title changes, since the new
 * title arrives through the chat-list poll rather than the request.
 */
export function RetitleButton({ chatId, title, className }: { chatId: string; title: string; className?: string }) {
  const retitle = useRetitleChat()
  const [waitingOn, setWaitingOn] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (waitingOn === null) return
    const t = setTimeout(() => setWaitingOn(null), RETITLE_WAIT_MS)
    return () => clearTimeout(t)
  }, [waitingOn])

  const busy = retitle.isPending || (waitingOn !== null && waitingOn === title)
  const onClick = () => {
    setError(null)
    setWaitingOn(title)
    retitle.mutate(chatId, {
      onError: (e) => {
        setWaitingOn(null)
        setError(e.message || 'Could not refresh the title')
      },
    })
  }

  return (
    <button
      type="button"
      onClick={onClick}
      disabled={busy}
      aria-label="Refresh title"
      aria-busy={busy}
      title={busy ? 'Picking a new title…' : (error ?? 'Refresh title — a quick model renames this chat from the conversation')}
      className={cn(
        'flex-none rounded-md p-1 hover:bg-surface-hover disabled:hover:bg-transparent',
        error ? 'text-status-failed' : 'text-text-muted hover:text-text-strong',
        className,
      )}
    >
      <RefreshCw size={14} className={cn(busy && 'animate-spin')} />
    </button>
  )
}
