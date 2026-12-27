import { useEffect, useMemo, useRef, useState, type RefObject } from 'react'
import type { Message } from '@/api/types'
import { useChatTranscript } from '@/api/hooks'
import { collectChatMedia, mediaKey, type ChatMediaItem } from '@/lib/chatMedia'
import { putCursor } from '@/lib/cursor'
import { flash } from '@/lib/keymap'

interface Transcript {
  chatId: string
  // The live, paged transcript the conversation renders.
  messages: Message[]
  scrollRef: RefObject<HTMLDivElement | null>
  // A hidden transcript has no boxes to scroll to, so Show in chat waits until it is on screen.
  shown: boolean
  hasOlder: boolean
  loadingOlder: boolean
  loadOlder: () => void
}

// useChatMedia lists what the chat shared and finds it again in the transcript. The whole history is
// read only while the panel is open; the rendered pages keep the list current between reads.
export function useChatMedia({ chatId, messages, scrollRef, shown, hasOlder, loadingOlder, loadOlder }: Transcript, open: boolean) {
  const { data: history, isLoading } = useChatTranscript(chatId, open)
  const items = useMemo(() => {
    const bySeq = new Map<number, Message>()
    for (const m of history ?? []) bySeq.set(m.seq, m)
    for (const m of messages) bySeq.set(m.seq, m)
    const all = [...bySeq.values()].sort((a, b) => a.seq - b.seq)
    return collectChatMedia(all, chatId, window.location.origin)
  }, [history, messages, chatId])

  const [target, setTarget] = useState<ChatMediaItem | null>(null)
  // The oldest message when the last page was asked for: a page that adds nothing (it failed) ends the walk.
  const askedAt = useRef<number | null>(null)
  const showInChat = (item: ChatMediaItem) => {
    askedAt.current = null
    setTarget(item)
  }
  useEffect(() => {
    const scroller = scrollRef.current
    if (!target || !scroller || !shown) return
    const row = scroller.querySelector<HTMLElement>(`[data-cursor="message"][data-seq="${target.seq}"]`)
    if (row) {
      setTarget(null)
      revealShared(scroller, row, target)
    } else if (loadingOlder) {
      return
    } else if (hasOlder && askedAt.current !== messages[0]?.seq) {
      askedAt.current = messages[0]?.seq ?? null
      loadOlder()
    } else {
      setTarget(null)
      flash(hasOlder ? 'Couldn’t load older messages, try again' : 'That message is no longer in this chat')
    }
  }, [target, shown, messages, hasOlder, loadingOlder, loadOlder, scrollRef])

  return { items, loading: open && isLoading, showInChat }
}

// revealShared puts the cursor on the message and brings the shared thing itself into view, briefly lit.
function revealShared(scroller: HTMLElement, row: HTMLElement, item: ChatMediaItem) {
  const origin = window.location.origin
  const shown = Array.from(row.querySelectorAll<HTMLElement>('img[src], a[href]')).find((el) => {
    const raw = el.getAttribute('src') ?? el.getAttribute('href') ?? ''
    return mediaKey(raw, origin) === item.key
  })
  putCursor(scroller, row)
  const lit = shown?.closest<HTMLElement>('a') ?? shown ?? row
  if (shown) lit.scrollIntoView({ block: 'center' })
  lit.animate?.(
    [{ boxShadow: '0 0 0 3px var(--color-primary)' }, { boxShadow: '0 0 0 3px transparent' }],
    { duration: 1800, easing: 'ease-out' },
  )
}
