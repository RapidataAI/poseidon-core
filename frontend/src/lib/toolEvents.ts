import type { Message, ToolEvent } from '@/api/types'

// A turn starts at a user message; its tool calls are the ones logged before the next one.
export interface Turn {
  // Index into the transcript of the turn's last message, where its "What I did" goes.
  after: number
  startedAt?: string
  events: ToolEvent[]
}

// turnsOf assigns each logged tool call to the turn it happened in, by time. A call logged
// before the first user message joins the first turn.
export function turnsOf(messages: Message[], events: ToolEvent[]): Turn[] {
  if (messages.length === 0 || events.length === 0) return []
  const starts: number[] = []
  messages.forEach((m, i) => {
    if (m.role === 'user' && m.createdAt) starts.push(i)
  })
  if (starts.length === 0) return [{ after: messages.length - 1, startedAt: messages[0].createdAt, events }]
  const turns: Turn[] = starts.map((start, k) => ({
    after: (starts[k + 1] ?? messages.length) - 1,
    startedAt: messages[start].createdAt,
    events: [],
  }))
  const begins = starts.map((i) => new Date(messages[i].createdAt!).getTime())
  for (const ev of events) {
    const at = new Date(ev.at).getTime()
    let k = 0
    while (k + 1 < begins.length && begins[k + 1] <= at) k++
    turns[k].events.push(ev)
  }
  return turns.filter((t) => t.events.length > 0)
}
