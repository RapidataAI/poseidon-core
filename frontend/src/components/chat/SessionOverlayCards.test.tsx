import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import type { Session } from '@/api/types'
import type { Contributor } from '@/modules/types'
import { needsYou, usageLimited } from '@/lib/sessions'
import { SessionOverlayCards } from './SessionOverlayCards'

// A module declares its overlay field on Session by declaration merging, as here.
declare module '@/api/types' {
  interface Session {
    pendingWidgets?: string[]
  }
}

vi.mock('@/modules/slots', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/modules/slots')>()
  const { createElement } = await import('react')
  const widgets: Contributor = {
    id: 'widgets',
    sessionOverlays: {
      pendingWidgets: {
        needsYou: (v) => v.length > 0,
        ChatCard: ({ value, chatId, sessionKey }) => createElement('p', null, `${value.join(',')} for ${chatId} on ${sessionKey || 'vessel'}`),
      },
    },
  }
  return { ...actual, sessionOverlays: () => actual.sessionOverlays([...actual.contributors(), widgets]) }
})

const session = (over: Partial<Session>): Session =>
  ({ name: 'session-abc', phase: 'Sleeping', ready: false, mode: 'cli', ...over }) as Session

describe('session overlays', () => {
  it('let a module flag a session as needing you', () => {
    expect(needsYou(session({ pendingWidgets: ['w1'] }))).toBe(true)
    expect(needsYou(session({ pendingWidgets: [] }))).toBe(false)
    expect(needsYou(session({}))).toBe(false)
    expect(needsYou(session({ needsYou: true }))).toBe(true)
    const deadEnd = { prs: [{ repo: 'o/b', number: 2, state: 'closed' }, { repo: 'o/a', number: 1, state: 'closed' }] } as Partial<Session>
    expect(needsYou(session(deadEnd))).toBe(true)
    expect(needsYou(session({ ...deadEnd, blockDismissed: 'closed:o/a#1,o/b#2' }))).toBe(false)
    expect(needsYou(session({ ...deadEnd, blockDismissed: 'closed:o/a#1' }))).toBe(true)
  })

  it('keep a usage limit out of needs-you, on its own session only', () => {
    const limited = session({ chats: { a: { activity: 'idle', limit: 'billing_error' } } })
    expect(needsYou(limited)).toBe(false)
    expect(needsYou(limited, 'a')).toBe(false)
    expect(usageLimited(limited, 'a')).toBe(true)
    expect(usageLimited(limited, 'b')).toBe(false)
  })

  it('render a module\'s chat card for the chat', () => {
    render(<SessionOverlayCards session={session({ pendingWidgets: ['w1', 'w2'] })} chatId="c1" sessionKey="k1" />)
    expect(screen.getByText('w1,w2 for c1 on k1')).toBeInTheDocument()
  })
})
