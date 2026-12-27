import type { Chat } from '@/api/types'

export type ParentKind = 'fork' | 'subtask'

export interface ChatLineage {
  parent?: { chat: Chat; kind: ParentKind }
  forks: Chat[]
  subtasks: Chat[]
}

// isForkOf: a fork shares its parent's vessel as a keyed session; a decomposition
// subtask always runs on a vessel of its own.
export function isForkOf(child: Chat, parent?: Chat): boolean {
  return !!parent && !!child.sessionKey && !!child.vessel && child.vessel === parent.vessel
}

// chatChildren maps a parent id to its children, skipping a child whose parent isn't in the list.
export function chatChildren(chats: Chat[]): Map<string, Chat[]> {
  const ids = new Set(chats.map((c) => c.id))
  const out = new Map<string, Chat[]>()
  for (const c of chats) {
    if (!c.parentChatId || !ids.has(c.parentChatId)) continue
    out.set(c.parentChatId, [...(out.get(c.parentChatId) ?? []), c])
  }
  return out
}

export function chatLineage(chat: Chat, chats: Chat[]): ChatLineage {
  const up = chat.parentChatId ? chats.find((c) => c.id === chat.parentChatId) : undefined
  const kids = chats.filter((c) => c.parentChatId === chat.id)
  return {
    parent: up && { chat: up, kind: isForkOf(chat, up) ? 'fork' : 'subtask' },
    forks: kids.filter((k) => isForkOf(k, chat)),
    subtasks: kids.filter((k) => !isForkOf(k, chat)),
  }
}

// subtaskTree is every decomposition subtask under chat, at any depth, parents before their children.
export function subtaskTree(chat: Chat, chats: Chat[]): Chat[] {
  const kids = chatChildren(chats)
  const out: Chat[] = []
  const seen = new Set([chat.id])
  const walk = (parent: Chat) => {
    for (const k of kids.get(parent.id) ?? []) {
      if (seen.has(k.id) || isForkOf(k, parent)) continue
      seen.add(k.id)
      out.push(k)
      walk(k)
    }
  }
  walk(chat)
  return out
}
