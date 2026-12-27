import { clockTime } from '@/lib/format'
import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { StatusPill } from './ChatHeader'
import type { ChatWaitingOn, Session } from '@/api/types'

const base: Session = {
  name: 'ves-1',
  phase: 'Running',
  ready: true,
  mode: 'cli',
  createdAt: '2026-12-05T10:00:00Z',
  chat: 'own',
}

interface Case {
  name: string
  session: Session
  chatId?: string
  waitingOn?: ChatWaitingOn
  variant: 'inline' | 'pill' | 'dot'
  wantText?: string | RegExp
  wantLabel?: string
  wantTitle?: string
  wantTone: string
}

const cases: Case[] = [
  {
    name: 'working inline',
    session: { ...base, chats: { own: { activity: 'busy' } } },
    variant: 'inline',
    wantText: /working/i,
    wantTone: 'text-accent-live',
  },
  {
    name: 'working pill',
    session: { ...base, chats: { own: { activity: 'busy' } } },
    variant: 'pill',
    wantText: 'Working',
    wantTone: 'text-accent-live',
  },
  {
    name: 'working dot',
    session: { ...base, chats: { own: { activity: 'busy' } } },
    variant: 'dot',
    wantLabel: 'Working',
    wantTone: 'bg-accent-live',
  },
  {
    name: 'failed inline keeps Failed phase label (not awaiting your input)',
    session: { ...base, phase: 'Failed', failureReason: 'Evicted: memory' },
    variant: 'inline',
    wantText: 'Failed',
    wantTitle: 'Evicted: memory',
    wantTone: 'text-status-failed',
  },
  {
    name: 'failed pill surfaces Needs you via needsYou',
    session: { ...base, phase: 'Failed' },
    variant: 'pill',
    wantText: 'Needs you',
    wantTone: 'text-status-waiting',
  },
  {
    name: 'failed dot surfaces Needs you via needsYou',
    session: { ...base, phase: 'Failed' },
    variant: 'dot',
    wantLabel: 'Needs you',
    wantTone: 'bg-status-waiting',
  },
  {
    name: 'sleeping with pending question pill',
    session: {
      ...base,
      phase: 'Sleeping',
      pendingQuestions: [{ id: 'q1', chatId: 'own', questions: [{ question: 'Go?', options: [] }] }],
    },
    variant: 'pill',
    wantText: 'Needs you',
    wantTone: 'text-status-waiting',
  },
  {
    name: 'sleeping with pending question dot',
    session: {
      ...base,
      phase: 'Sleeping',
      pendingQuestions: [{ id: 'q1', chatId: 'own', questions: [{ question: 'Go?', options: [] }] }],
    },
    variant: 'dot',
    wantLabel: 'Needs you',
    wantTone: 'bg-status-waiting',
  },
  {
    name: 'sleeping with pending question inline keeps Sleeping',
    session: {
      ...base,
      phase: 'Sleeping',
      pendingQuestions: [{ id: 'q1', chatId: 'own', questions: [{ question: 'Go?', options: [] }] }],
    },
    variant: 'inline',
    wantText: 'Sleeping',
    wantTone: 'text-text-muted',
  },
  {
    name: 'usage limit pill',
    session: { ...base, chats: { own: { limit: 'usage' } } },
    variant: 'pill',
    wantText: 'Usage limit',
    wantTone: 'text-status-failed',
  },
  {
    name: 'usage limit pill with a scheduled resume',
    session: { ...base, chats: { own: { limit: 'rate_limit', limitResumeAt: '2026-12-11T14:02:00Z' } } },
    variant: 'pill',
    wantText: `Usage limit · continues ${clockTime('2026-12-11T14:02:00Z')}`,
    wantTone: 'text-status-failed',
  },
  {
    name: 'usage limit inline',
    session: { ...base, chats: { own: { limit: 'rate_limit' } } },
    variant: 'inline',
    wantText: 'usage limit',
    wantTone: 'text-status-failed',
  },
  {
    name: 'usage limit dot',
    session: { ...base, chats: { own: { limit: 'usage' } } },
    variant: 'dot',
    wantLabel: 'Usage limit',
    wantTone: 'bg-status-failed',
  },
  {
    name: 'waiting on teammate inline',
    session: base,
    waitingOn: { who: 'Ada', what: 'review' },
    variant: 'inline',
    wantText: 'waiting on Ada',
    wantTone: 'text-text-muted',
  },
  {
    name: 'waiting on teammate pill',
    session: base,
    waitingOn: { who: 'Ada', what: 'review' },
    variant: 'pill',
    wantText: 'Waiting on Ada',
    wantTone: 'text-text-muted',
  },
  {
    name: 'running idle inline',
    session: base,
    variant: 'inline',
    wantText: 'Running',
    wantTone: 'text-status-running',
  },
  {
    name: 'running idle pill',
    session: base,
    variant: 'pill',
    wantText: 'Idle',
    wantTone: 'text-text-muted',
  },
  {
    name: 'running idle dot',
    session: base,
    variant: 'dot',
    wantLabel: 'Idle',
    wantTone: 'bg-border-strong',
  },
  {
    name: 'a chat ignores a busy sibling on its vessel',
    session: { ...base, chats: { other: { activity: 'busy' }, mine: { activity: 'idle' } } },
    chatId: 'mine',
    variant: 'pill',
    wantText: 'Idle',
    wantTone: 'text-text-muted',
  },
]

describe('StatusPill', () => {
  it.each(cases)('$name', ({ session, chatId = 'own', waitingOn, variant, wantText, wantLabel, wantTitle, wantTone }) => {
    const { container } = render(
      <StatusPill session={session} chatId={chatId} waitingOn={waitingOn} variant={variant} />,
    )
    if (wantLabel) {
      const dot = screen.getByRole('img', { name: wantLabel })
      expect(dot).toHaveClass(wantTone)
    } else if (wantText) {
      expect(screen.getByText(wantText)).toBeInTheDocument()
      expect(container.firstElementChild).toHaveClass(wantTone)
    }
    if (wantTitle) expect(container.firstElementChild).toHaveAttribute('title', wantTitle)
  })

  it('renders nothing when session is absent', () => {
    const { container } = render(<StatusPill chatId="own" />)
    expect(container).toBeEmptyDOMElement()
  })
})
