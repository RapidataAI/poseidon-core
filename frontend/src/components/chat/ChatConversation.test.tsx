import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import { renderWithProviders } from '@/test/utils'
import { ChatConversation } from './ChatConversation'
import { SENT_TTL_MS, enqueueSend, startOutbox } from '@/lib/outbox'
import { chatViews, opensOnTerminal } from '@/lib/stage'
import { ls } from '@/lib/storage'
import type { Chat, Session } from '@/api/types'

class FakeEventSource {
  static instances: FakeEventSource[] = []
  onmessage: ((e: MessageEvent) => void) | null = null
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  closed = false
  url: string
  constructor(url: string) {
    this.url = url
    FakeEventSource.instances.push(this)
  }
  emit(data: unknown) {
    this.onmessage?.(new MessageEvent('message', { data: JSON.stringify(data) }))
  }
  close() {
    this.closed = true
  }
}

function jsonResponse(body: unknown) {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
}

describe('ChatConversation polling and streaming', () => {
  afterEach(() => {
    chatViews.remove()
    opensOnTerminal.set(false)
    localStorage.clear()
    FakeEventSource.instances = []
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('polls at 4s on sleeping vessels, streams deltas in the live bubble, and drops unmatched sent sends back to 4s after SENT_TTL_MS', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] })
    vi.setSystemTime(new Date('2026-12-05T12:00:00Z'))
    vi.stubGlobal('EventSource', FakeEventSource)

    let messagePolls = 0
    const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      if (url.includes('/messages')) {
        messagePolls++
        return Promise.resolve(jsonResponse({ items: [{ seq: 1, role: 'assistant', text: 'hello' }], hasMore: false }))
      }
      if (url.includes('/prompt') && init?.method === 'POST') {
        return Promise.resolve(new Response(null, { status: 204 }))
      }
      return Promise.resolve(jsonResponse({ items: [] }))
    })
    vi.stubGlobal('fetch', fetchMock)

    const chat: Chat = { id: 'c-sleep', source: 'dashboard', vessel: 'ves-sleep', createdAt: '2026-12-05T11:00:00Z' }
    const session: Session = { name: 'ves-sleep', phase: 'Sleeping', ready: false, mode: 'cli', createdAt: '2026-12-05T11:00:00Z' }

    const { client } = renderWithProviders(
      <MemoryRouter>
        <ChatConversation chat={chat} session={session} />
      </MemoryRouter>,
    )

    await act(() => vi.advanceTimersByTimeAsync(100))
    expect(messagePolls).toBe(1)

    // Sleeping vessel must stay on the 4s idle poll, not 1.5s.
    await act(() => vi.advanceTimersByTimeAsync(3_500))
    expect(messagePolls).toBe(1)
    await act(() => vi.advanceTimersByTimeAsync(600))
    expect(messagePolls).toBe(2)

    // SSE delta renders in the live bubble.
    const es = FakeEventSource.instances.at(-1)!
    act(() => es.emit({ type: 'delta', text: 'streaming token' }))
    expect(screen.getByText('streaming token')).toBeInTheDocument()
    act(() => es.emit({ type: 'turn-end' }))

    // Enqueue a send whose POST succeeds (status = 'sent') but never matches a persisted echo;
    // fast 1.5s polling must expire back to 4s after SENT_TTL_MS even with unchanged poll responses.
    startOutbox(client)
    enqueueSend({ chatId: chat.id, vessel: 'ves-sleep', text: 'unmatched', images: [], previews: [], sinceSeq: 1 })
    await act(() => vi.advanceTimersByTimeAsync(1_600))
    const afterSent = messagePolls
    await act(() => vi.advanceTimersByTimeAsync(1_600))
    expect(messagePolls).toBeGreaterThan(afterSent)

    await act(() => vi.advanceTimersByTimeAsync(SENT_TTL_MS + 1_000))
    const afterExpiry = messagePolls
    await act(() => vi.advanceTimersByTimeAsync(3_500))
    expect(messagePolls).toBe(afterExpiry)
  })

  it('loads draft.<chatId> on mount and isolates drafts across chat switches without leaking', () => {
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(jsonResponse({ items: [], hasMore: false }))))
    ls.set('draft.chat-a', 'seeded draft A')
    ls.set('draft.chat-b', 'seeded draft B')

    const chatA: Chat = { id: 'chat-a', source: 'dashboard', vessel: 'ves-a', createdAt: '2026-12-05T11:00:00Z' }
    const chatB: Chat = { id: 'chat-b', source: 'dashboard', vessel: 'ves-b', createdAt: '2026-12-05T11:00:00Z' }
    const session: Session = { name: 'ves-a', phase: 'Running', ready: true, mode: 'cli', createdAt: '2026-12-05T11:00:00Z' }

    const { rerender } = renderWithProviders(
      <MemoryRouter>
        <ChatConversation chat={chatA} session={session} />
      </MemoryRouter>,
    )
    const box = screen.getByPlaceholderText(/Ask for follow-up/) as HTMLTextAreaElement
    expect(box.value).toBe('seeded draft A')

    rerender(
      <MemoryRouter>
        <ChatConversation chat={chatB} session={{ ...session, name: 'ves-b' }} />
      </MemoryRouter>,
    )
    expect(box.value).toBe('seeded draft B')
    expect(ls.get('draft.chat-a')).toBe('seeded draft A')

    fireEvent.change(box, { target: { value: 'edited B' } })
    expect(ls.get('draft.chat-b')).toBe('edited B')
    expect(ls.get('draft.chat-a')).toBe('seeded draft A')
  })

  it('renders vcs event runs with VCS labels and vcs read-only placeholder', async () => {
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
        if (url.includes('/messages')) {
          return Promise.resolve(
            jsonResponse({
              items: [
                { seq: 1, role: 'user', origin: 'vcs', text: 'PR #1 opened' },
                { seq: 2, role: 'user', origin: 'vcs', text: 'PR #1 merged' },
                { seq: 3, role: 'assistant', text: 'Done.' },
              ],
              hasMore: false,
            }),
          )
        }
        return Promise.resolve(jsonResponse({ items: [] }))
      }),
    )

    const chat: Chat = { id: 'c-vcs', source: 'vcs', createdAt: '2026-12-05T11:00:00Z' }
    renderWithProviders(
      <MemoryRouter>
        <ChatConversation chat={chat} />
      </MemoryRouter>,
    )

    expect(await screen.findByText('1 earlier VCS event')).toBeInTheDocument()
    expect(screen.getByLabelText('VCS event')).toBeInTheDocument()
    expect(screen.getByPlaceholderText(/Started on a pull request or issue/)).toBeInTheDocument()
  })

  it('shows a review comment relayed into the chat as its author\'s turn', async () => {
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
        if (url.includes('/messages')) {
          return Promise.resolve(
            jsonResponse({
              items: [
                { seq: 1, role: 'user', origin: 'review', sender: 'Ada', senderEmail: 'ada@x', text: 'why did it resolve?' },
                { seq: 2, role: 'assistant', text: 'A restart drained it.' },
              ],
              hasMore: false,
            }),
          )
        }
        return Promise.resolve(jsonResponse({ items: [] }))
      }),
    )

    renderWithProviders(
      <MemoryRouter>
        <ChatConversation chat={{ id: 'c-review', source: 'dashboard', createdAt: '2026-12-05T11:00:00Z' }} />
      </MemoryRouter>,
    )

    expect(await screen.findByText('why did it resolve?')).toBeInTheDocument()
    expect(screen.getByText('commented')).toBeInTheDocument()
    expect(screen.getByTitle('Review comment from Ada')).toBeInTheDocument()
  })

  it('shows an undelivered prompt whole, even with the pod asleep, and resends or edits it', async () => {
    vi.stubGlobal('EventSource', FakeEventSource)
    const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      if (url.includes('/resend') && init?.method === 'POST') return Promise.resolve(new Response(null, { status: 202 }))
      return Promise.resolve(jsonResponse({ items: [] }))
    })
    vi.stubGlobal('fetch', fetchMock)

    const prompt = `${'context '.repeat(60)}and the ask at the very end`
    const chat: Chat = { id: 'cht_x', source: 'dashboard', vessel: 'ves-x', sessionKey: 'chat-1', createdAt: '2026-12-05T11:00:00Z' }
    const session: Session = {
      name: 'ves-x', phase: 'Sleeping', ready: false, mode: 'cli', createdAt: '2026-12-05T11:00:00Z',
      chats: { cht_x: { activity: 'idle', undelivered: prompt } },
    }
    renderWithProviders(
      <MemoryRouter>
        <ChatConversation chat={chat} session={session} />
      </MemoryRouter>,
    )

    expect(await screen.findByText(/and the ask at the very end/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    expect(screen.getByRole<HTMLTextAreaElement>('textbox').value).toBe(prompt)

    fireEvent.click(screen.getByRole('button', { name: 'Resend' }))
    await screen.findByRole('button', { name: 'Resent' })
    const call = fetchMock.mock.calls.find(([u]) => String(u).includes('/api/sessions/ves-x/resend'))
    expect(JSON.parse(String(call?.[1]?.body))).toEqual({ chatId: 'cht_x' })
  })

  it('remembers terminal per chat across chat switches while keeping back navigation and explicit ?view= intact', () => {
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(jsonResponse({ items: [], hasMore: false }))))

    const chatA: Chat = { id: 'chat-a', source: 'dashboard', vessel: 'ves-a', createdAt: '2026-12-05T11:00:00Z' }
    const chatB: Chat = { id: 'chat-b', source: 'dashboard', vessel: 'ves-b', createdAt: '2026-12-05T11:00:00Z' }
    const sessA: Session = { name: 'ves-a', phase: 'Running', ready: true, mode: 'cli', url: 'https://ves-a.example', createdAt: '2026-12-05T11:00:00Z' }
    const sessB: Session = { name: 'ves-b', phase: 'Running', ready: true, mode: 'cli', url: 'https://ves-b.example', createdAt: '2026-12-05T11:00:00Z' }

    function Harness() {
      const navigate = useNavigate()
      const loc = useLocation()
      return (
        <>
          <output data-testid="loc">{loc.pathname + loc.search}</output>
          <button onClick={() => navigate('/chat/ves-a')}>go-a</button>
          <button onClick={() => navigate('/chat/ves-b')}>go-b</button>
          <button onClick={() => navigate('/chat/ves-a?view=chat')}>go-a-chat</button>
          <button onClick={() => navigate(-1)}>back</button>
          <Routes>
            <Route path="/chat/ves-a" element={<ChatConversation key={chatA.id} chat={chatA} session={sessA} />} />
            <Route path="/chat/ves-b" element={<ChatConversation key={chatB.id} chat={chatB} session={sessB} />} />
          </Routes>
        </>
      )
    }

    renderWithProviders(
      <MemoryRouter initialEntries={['/chat/ves-a']}>
        <Harness />
      </MemoryRouter>,
    )

    const tabSelected = (name: string) => screen.getAllByRole('tab', { name })[0].getAttribute('aria-selected')

    expect(tabSelected('Chat')).toBe('true')
    fireEvent.click(screen.getAllByRole('tab', { name: 'Terminal' })[0])
    expect(tabSelected('Terminal')).toBe('true')
    expect(screen.getByTestId('loc')).toHaveTextContent('/chat/ves-a?view=terminal')

    // Browser Back inside the same chat still returns to Chat rather than getting stuck on Terminal.
    fireEvent.click(screen.getByText('back'))
    expect(tabSelected('Chat')).toBe('true')
    expect(screen.getByTestId('loc')).toHaveTextContent('/chat/ves-a')

    // Switch back to Terminal, leave for another chat, and return to A without ?view=.
    fireEvent.click(screen.getAllByRole('tab', { name: 'Terminal' })[0])
    fireEvent.click(screen.getByText('go-b'))
    expect(tabSelected('Chat')).toBe('true')
    expect(screen.getByTestId('loc')).toHaveTextContent('/chat/ves-b')

    fireEvent.click(screen.getByText('go-a'))
    expect(tabSelected('Terminal')).toBe('true')
    expect(screen.getByTestId('loc')).toHaveTextContent('/chat/ves-a?view=terminal')

    // An explicit ?view= link wins without overwriting the remembered view.
    fireEvent.click(screen.getByText('go-b'))
    fireEvent.click(screen.getByText('go-a-chat'))
    expect(tabSelected('Chat')).toBe('true')
    fireEvent.click(screen.getByText('go-b'))
    fireEvent.click(screen.getByText('go-a'))
    expect(tabSelected('Terminal')).toBe('true')

    // Switching back to Chat forgets the override so returning to A opens on Chat.
    fireEvent.click(screen.getAllByRole('tab', { name: 'Chat' })[0])
    expect(tabSelected('Chat')).toBe('true')
    fireEvent.click(screen.getByText('go-b'))
    fireEvent.click(screen.getByText('go-a'))
    expect(tabSelected('Chat')).toBe('true')
  })

  it('restores a remembered view once the session arrives, including Chat when opensOnTerminal is on', () => {
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(jsonResponse({ items: [], hasMore: false }))))

    const chat: Chat = { id: 'chat-late', source: 'dashboard', vessel: 'ves-late', createdAt: '2026-12-05T11:00:00Z' }
    const session: Session = { name: 'ves-late', phase: 'Running', ready: true, mode: 'cli', url: 'https://ves-late.example', createdAt: '2026-12-05T11:00:00Z' }

    // 1. Saved terminal view restores after session loads.
    chatViews.set({ 'chat-late': 'terminal' })
    const first = renderWithProviders(
      <MemoryRouter initialEntries={['/chat/ves-late']}>
        <ChatConversation chat={chat} session={undefined} />
      </MemoryRouter>,
    )
    first.rerender(
      <MemoryRouter initialEntries={['/chat/ves-late']}>
        <ChatConversation chat={chat} session={session} />
      </MemoryRouter>,
    )
    expect(screen.getAllByRole('tab', { name: 'Terminal' })[0]).toHaveAttribute('aria-selected', 'true')
    first.unmount()

    // 2. With opensOnTerminal on, a saved Chat view survives the initial session=undefined render.
    opensOnTerminal.set(true)
    chatViews.set({ 'chat-late': 'chat' })
    const second = renderWithProviders(
      <MemoryRouter initialEntries={['/chat/ves-late']}>
        <ChatConversation chat={chat} session={undefined} />
      </MemoryRouter>,
    )
    second.rerender(
      <MemoryRouter initialEntries={['/chat/ves-late']}>
        <ChatConversation chat={chat} session={session} />
      </MemoryRouter>,
    )
    expect(screen.getAllByRole('tab', { name: 'Chat' })[0]).toHaveAttribute('aria-selected', 'true')
  })
})
