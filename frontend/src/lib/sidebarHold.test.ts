import { describe, expect, it } from 'vitest'
import type { Chat, SidebarResponse, SidebarServerSection } from '@/api/types'
import { holdSidebar } from './sidebarHold'

const chat = (id: string): Chat => ({ id, title: id, source: 'dashboard', createdAt: '', lastActive: '' })

type Sec = { rows: string; total?: number; pins?: string }

// view is a sidebar of sections, each row one letter; pins is every chat a rendered section lays out.
function view(secs: Record<string, string | Sec>, extra: Partial<SidebarResponse> = {}): SidebarResponse {
  const sections = Object.entries(secs).map(([id, v]): SidebarServerSection => {
    const { rows, total = rows.length, pins } = typeof v === 'string' ? { rows: v } : (v as Sec)
    const layout = pins === undefined ? undefined : { available: true, chats: [...pins].map(chat) }
    return { id, title: id, page: 3, total, groups: [{ total, chats: [...rows].map(chat) }], layout }
  })
  return { tab: 'all', tabs: [], sections, nested: [], warnings: [], ...extra }
}

const located = (id: string) => ({ located: { chatId: id, rootId: id } })

describe('holdSidebar', () => {
  it.each([
    { name: 'order and moves', drawn: view({ you: 'a', open: 'bcd' }), now: view({ you: 'c', open: 'dab' }), want: { you: 'a', open: 'bcd' } },
    { name: 'a row the server dropped', drawn: view({ open: 'abc' }), now: view({ open: 'ac' }), want: { open: 'abc' } },
    { name: 'a new chat out', drawn: view({ you: '', open: 'ab' }), now: view({ you: 'x', open: 'yab' }), want: { you: '', open: 'ab' } },
    { name: 'a page refilled after a row left', drawn: view({ you: '', open: { rows: 'abc', total: 9 } }), now: view({ you: 'a', open: { rows: 'bcd', total: 8 } }), want: { you: '', open: 'abc' } },
    { name: 'a pinned chat that starts asking', drawn: view({ you: '', pinned: { rows: 'pq', pins: 'pq' } }), now: view({ you: 'p', pinned: { rows: 'q', pins: 'pq' } }), want: { you: '', pinned: 'pq' } },
    { name: 'a pinned chat that stops asking', drawn: view({ you: 'p', pinned: { rows: 'q', pins: 'pq' } }), now: view({ you: '', pinned: { rows: 'pq', pins: 'pq' } }), want: { you: 'p', pinned: 'q' } },
  ])('holds $name', ({ drawn, now, want }) => {
    expect(rows(holdSidebar(drawn, now, new Set()))).toEqual(want)
  })

  it.each([
    { name: 'a chat acted on', drawn: view({ open: 'abc', done: 'd' }), now: view({ open: 'ca', done: 'bd' }), acted: 'b', want: { open: 'ac', done: 'bd' } },
    { name: 'a chat brought back by Undo', drawn: view({ open: 'ac' }), now: view({ open: 'abc' }), acted: 'b', want: { open: 'abc' } },
    { name: 'a section opened', drawn: view({ open: 'a', done: { rows: '', total: 2 } }), now: view({ open: 'a', done: 'xy' }), want: { open: 'a', done: 'xy' } },
    { name: 'a section folded', drawn: view({ open: 'ab', done: 'x' }), now: view({ open: { rows: '', total: 2 }, done: 'x' }), want: { open: '', done: 'x' } },
    { name: 'more rows asked for', drawn: view({ open: { rows: 'abc', total: 6 } }), now: view({ open: 'cabdef' }), want: { open: 'abcdef' } },
    { name: 'the opened chat', drawn: view({ open: 'ab' }), now: view({ open: 'xab' }, located('x')), want: { open: 'xab' } },
    { name: 'a pin', drawn: view({ pinned: { rows: 'p', pins: 'p' }, open: 'ab' }), now: view({ pinned: { rows: 'pa', pins: 'pa' }, open: 'b' }), want: { pinned: 'pa', open: 'b' } },
    { name: 'an unpin', drawn: view({ pinned: { rows: 'pq', pins: 'pq' }, open: 'a' }), now: view({ pinned: { rows: 'q', pins: 'q' }, open: 'ap' }), want: { pinned: 'q', open: 'ap' } },
    { name: 'a pin dragged to a new place', drawn: view({ pinned: { rows: 'pqr', pins: 'pqr' } }), now: view({ pinned: { rows: 'qrp', pins: 'qrp' } }), dragged: 'p', want: { pinned: 'qrp' } },
    { name: 'another tab', drawn: view({ open: 'ab' }), now: view({ open: 'ba' }, { tab: 'mine' }), want: { open: 'ba' } },
  ])('shows $name at once', ({ drawn, now, acted = '', dragged, want }) => {
    expect(rows(holdSidebar(drawn, now, new Set(acted), dragged))).toEqual(want)
  })
})

function rows(v: SidebarResponse) {
  return Object.fromEntries(v.sections.map((s) => [s.id, s.groups.flatMap((g) => g.chats.map((c) => c.id)).join('')]))
}
