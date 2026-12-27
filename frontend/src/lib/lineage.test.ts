import { describe, expect, it } from 'vitest'
import type { Chat } from '@/api/types'
import { chatChildren, chatLineage, subtaskTree } from './lineage'

const chat = (c: Partial<Chat> & { id: string }): Chat => ({ source: 'dashboard', ...c }) as Chat

describe('chatLineage', () => {
  const parent = chat({ id: 'p', vessel: 'session-p' })
  const fork = chat({ id: 'f', vessel: 'session-p', sessionKey: 'chat-f', parentChatId: 'p' })
  const subtask = chat({ id: 's', vessel: 'session-s', parentChatId: 'p' })
  const orphan = chat({ id: 'o', parentChatId: 'gone' })
  const all = [parent, fork, subtask, orphan]

  it('splits children into forks and subtasks', () => {
    expect(chatLineage(parent, all)).toEqual({ parent: undefined, forks: [fork], subtasks: [subtask] })
  })

  it('names the kind of parent a chat came from', () => {
    expect(chatLineage(fork, all).parent).toEqual({ chat: parent, kind: 'fork' })
    expect(chatLineage(subtask, all).parent).toEqual({ chat: parent, kind: 'subtask' })
    expect(chatLineage(orphan, all).parent).toBeUndefined()
  })

  it('leaves an orphan out of chatChildren', () => {
    expect([...chatChildren(all).entries()]).toEqual([['p', [fork, subtask]]])
  })
})

describe('subtaskTree', () => {
  it('walks subtasks at every depth, parents first, and skips forks', () => {
    const root = chat({ id: 'r', vessel: 'session-r' })
    const fork = chat({ id: 'f', vessel: 'session-r', sessionKey: 'chat-f', parentChatId: 'r' })
    const a = chat({ id: 'a', vessel: 'session-a', parentChatId: 'r' })
    const a1 = chat({ id: 'a1', vessel: 'session-a1', parentChatId: 'a' })
    const b = chat({ id: 'b', vessel: 'session-b', parentChatId: 'r' })
    expect(subtaskTree(root, [root, fork, a, a1, b]).map((c) => c.id)).toEqual(['a', 'a1', 'b'])
  })
})
