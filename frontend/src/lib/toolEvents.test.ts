import { describe, expect, it } from 'vitest'
import type { Message, ToolEvent } from '@/api/types'
import { turnsOf } from './toolEvents'

const at = (min: number) => new Date(Date.UTC(2026, 9, 18, 10, min)).toISOString()
const msg = (role: Message['role'], min: number, seq: number): Message => ({ role, text: role, seq, createdAt: at(min) })
let id = 0
const ev = (verb: string, min: number, extra: Partial<ToolEvent> = {}): ToolEvent => ({ id: ++id, at: at(min), tool: verb, verb, ...extra })

describe('turnsOf', () => {
  it('puts each call after the last message of the turn it happened in', () => {
    const messages = [msg('user', 0, 1), msg('assistant', 5, 2), msg('assistant', 9, 3), msg('user', 10, 4), msg('assistant', 12, 5)]
    const turns = turnsOf(messages, [ev('Read', 1), ev('Edit', 6), ev('Run', 11)])
    expect(turns.map((t) => [t.after, t.events.map((e) => e.verb)])).toEqual([
      [2, ['Read', 'Edit']],
      [4, ['Run']],
    ])
  })

  it('puts a running turn\'s calls after its prompt', () => {
    const turns = turnsOf([msg('user', 0, 1)], [ev('Read', 1)])
    expect(turns).toEqual([expect.objectContaining({ after: 0 })])
  })
})
