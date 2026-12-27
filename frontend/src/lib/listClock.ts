import { useEffect, useState } from 'react'
import type { Chat } from '@/api/types'

// useListClock is now, moved on whenever one of chats reaches a time changesAt names, so a section
// that takes a chat until a time (a snooze) lets it go unprompted.
export function useListClock(chats: Chat[], changesAt?: (c: Chat) => number | undefined): number {
  const [now, setNow] = useState(() => Date.now())
  const next = chats.reduce((soonest, c) => {
    const t = changesAt?.(c) ?? NaN
    return t > now && t < soonest ? t : soonest
  }, Infinity)
  useEffect(() => {
    if (next === Infinity) return
    const t = setTimeout(() => setNow(Date.now()), Math.min(next - Date.now() + 50, 2 ** 31 - 1))
    return () => clearTimeout(t)
  }, [next])
  return now
}
