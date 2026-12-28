import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, renderHook, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import type { Chat, Session } from '@/api/types'
import { slideRowActions } from '@/lib/sidebarPrefs'
import { flushAction, undoAll } from '@/lib/pendingAction'
import { closeShareDialog, useShareDialogChatId } from '@/lib/shareDialog'
import { UndoToast } from './UndoToast'
import { stubFetchRoutes, type Captured } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { placeSidebar } from '@/test/sidebar'
import { ChatList } from './ChatList'

const now = new Date().toISOString()

function chat(id: string, extra: Partial<Chat> = {}): Chat {
  return { id, title: id, source: 'dashboard', vessel: id, createdAt: now, lastActive: now, state: 'open', ...extra }
}

const asking: Session = {
  name: 'asking',
  phase: 'Running',
  ready: true,
  mode: 'cli',
  createdAt: now,
  chat: 'asking',
  chats: { asking: { activity: 'waiting' } },
  pendingQuestions: [
    { id: 'q1', chatId: 'asking', questions: [{ question: 'Delete the tests or skip them?', options: [{ label: 'Delete' }, { label: 'Skip' }] }] },
  ],
}

const ask = { state: 'you' as const, stateReason: 'Delete the tests or skip them?' }
const chats = [chat('asking', ask), chat('mine'), chat('shared', { ownerEmail: 'mona@example.com' })]
let extraChats: Chat[] = []
let extraSessions: Session[] = []
let chatSessions: Session[] = []
let fetchCalls: Captured[] = []

function stubApi() {
  fetchCalls = stubFetchRoutes([
    { match: (url) => url.endsWith('/shares'), body: { items: [] } },
    {
      match: '/api/sidebar',
      respond: (url) => {
        const live = new Map([asking, ...extraSessions, ...chatSessions].map((s) => [s.name, s]))
        return placeSidebar([...chats, ...extraChats].map((c) => ({ ...c, live: c.vessel ? live.get(c.vessel) : undefined })), url)
      },
    },
    { match: '/api/auth/user', body: { email: 'riley@example.com', name: 'Riley' } },
  ])
}

function Where() {
  return <span data-testid="where">{useLocation().pathname}</span>
}

function Go() {
  const navigate = useNavigate()
  return <button type="button" onClick={() => navigate('/chat/oldkid')}>go</button>
}

function renderList(props: Parameters<typeof ChatList>[0], at = '/') {
  stubApi()
  const page = <><ChatList {...props} /><Where /><Go /><UndoToast /></>
  return renderWithProviders(
    <MemoryRouter initialEntries={[at]}>
      <Routes>
        <Route path="/chat/:chatId" element={page} />
        <Route path="*" element={page} />
      </Routes>
    </MemoryRouter>,
  )
}

function called(url: string, method: string) {
  return vi.mocked(fetch).mock.calls.find(([u, init]) => String(u) === url && init?.method === method)
}

afterEach(() => {
  undoAll()
  // A flushed action's refetch re-renders the list; unmount it before its stubbed globals go.
  cleanup()
  vi.unstubAllGlobals()
  fetchCalls = []
  extraChats = []
  extraSessions = []
  chatSessions = []
  slideRowActions.set(false)
})

describe('ChatList', () => {
  it('lifts a chat waiting on the reader and opens it rather than answering in place', async () => {
    renderList({})
    const section = await screen.findByText('Needs you')
    const lifted = section.closest('[data-part="needs-you"]') as HTMLElement
    expect(within(lifted).queryByText('mine')).not.toBeInTheDocument()
    expect(within(lifted).queryByRole('button', { name: 'Skip' })).not.toBeInTheDocument()
    fireEvent.click(within(lifted).getByRole('link', { name: '“Delete the tests or skip them?”' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/chat/asking')
    expect(fetchCalls.filter((c) => c.method === 'POST')).toHaveLength(0)
  })

  it('quotes a lifted chat\'s ask under its own row, above its subchats', async () => {
    extraChats = [chat('sub', { parentChatId: 'asking' })]
    renderList({ compact: true })
    const lifted = (await screen.findByText('Needs you')).closest('[data-part="needs-you"]') as HTMLElement
    const ask = within(lifted).getByRole('link', { name: '“Delete the tests or skip them?”' })
    const sub = within(lifted).getByText('sub')
    expect(ask.compareDocumentPosition(sub) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('opens the row menu from a lifted chat\'s ask', async () => {
    renderList({})
    const lifted = (await screen.findByText('Needs you')).closest('[data-part="needs-you"]') as HTMLElement
    fireEvent.contextMenu(within(lifted).getByRole('link', { name: '“Delete the tests or skip them?”' }))
    expect(await screen.findByRole('menuitem', { name: 'Rename…' })).toBeInTheDocument()
  })

  it('lifts every chat that needs the reader with its reason, three at a time', async () => {
    extraChats = [
      ...['w1', 'w2'].map((id) => chat(id, { state: 'you', stateReason: `${id}?` })),
      chat('broken', { state: 'you', stateReason: 'Vessel failed' }),
    ]
    renderList({})
    const lifted = (await screen.findByText('Needs you')).closest('[data-part="needs-you"]') as HTMLElement
    expect(within(lifted).getAllByRole('link', { name: /^“/ })).toHaveLength(3)
    fireEvent.click(within(lifted).getByRole('button', { name: '+1 more waiting' }))
    expect(within(lifted).getAllByRole('link', { name: /^“/ })).toHaveLength(4)
    expect(within(lifted).getByRole('link', { name: '“Vessel failed”' })).toBeInTheDocument()
  })

  it('marks a chat that hit a usage limit with an icon, keeping it in its section', async () => {
    extraSessions = [{ name: 'capped', phase: 'Running', ready: true, mode: 'cli', createdAt: now, chats: { capped: { limit: 'rate_limit' } } }]
    extraChats = [chat('capped')]
    renderList({})
    const row = (await screen.findByText('capped')).closest('a') as HTMLElement
    expect(within(row).getByLabelText('Usage limit reached')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Usage limit/ })).not.toBeInTheDocument()
  })

  it('shows only the reader\'s own chats or only shared ones', async () => {
    const { unmount } = renderList({ tab: 'shared' })
    expect(await screen.findByText('shared')).toBeInTheDocument()
    expect(screen.queryByText('mine')).not.toBeInTheDocument()
    unmount()
    renderList({ tab: 'mine' })
    expect(await screen.findByText('mine')).toBeInTheDocument()
    expect(screen.queryByText('shared')).not.toBeInTheDocument()
  })

  it('steps through rows with j and k, and r opens the chat that needs you', async () => {
    renderList({ keyboard: true, query: '' })
    await screen.findByText('Needs you')
    const rows = () => Array.from(document.querySelectorAll<HTMLAnchorElement>('a[data-chat-row]'))
    fireEvent.keyDown(window, { key: 'j' })
    expect(document.activeElement).toBe(rows()[0])
    fireEvent.keyDown(window, { key: 'j' })
    expect(document.activeElement).toBe(rows()[1])
    fireEvent.keyDown(window, { key: 'k' })
    expect(document.activeElement).toBe(rows()[0])
    fireEvent.keyDown(window, { key: 'r' })
    expect(screen.getByTestId('where')).toHaveTextContent('/chat/asking')
  })

  it('draws a compact row\'s state as its icon and a subchat under a tree line', async () => {
    const idle: Session = { ...asking, chats: undefined, pendingQuestions: undefined }
    extraSessions = [
      { ...idle, name: 'busy', chats: { busy: { activity: 'busy', lastActive: now } } },
      { ...idle, name: 'asleep', phase: 'Sleeping' },
      { ...idle, name: 'resting' },
    ]
    extraChats = [chat('busy', { state: 'working' }), chat('asleep'), chat('resting'), chat('kid', { parentChatId: 'busy' })]
    renderList({ compact: true })
    const row = async (id: string) => (await screen.findByText(id)).closest('[data-part="chat-row"]') as HTMLElement
    expect(within(await row('busy')).getByRole('img', { name: 'Working' })).toBeInTheDocument()
    expect(within(await row('asleep')).getByLabelText('Sleeping')).toBeInTheDocument()
    expect(within(await row('resting')).queryByLabelText(/Working|Sleeping/)).not.toBeInTheDocument()
    expect((await row('kid')).querySelector('[aria-hidden] > span')).not.toBeNull()
    fireEvent.click(within(await row('busy')).getByRole('button', { name: 'Collapse fleet' }))
    expect(screen.queryByText('kid')).not.toBeInTheDocument()
  })

  it('folds a fleet\'s finished subchats into a Done folder that opens on click', async () => {
    extraChats = [
      chat('lead'),
      chat('live', { parentChatId: 'lead' }),
      chat('fin1', { state: 'done', parentChatId: 'lead' }),
      chat('fin2', { state: 'done', parentChatId: 'lead' }),
    ]
    renderList({ compact: true })
    await screen.findByText('live')
    expect(screen.queryByText('fin1')).not.toBeInTheDocument()
    const folder = document.querySelector('[data-part="chat-done-folder"]') as HTMLElement
    expect(folder).toHaveTextContent('Done2')
    fireEvent.click(folder)
    expect(await screen.findByText('fin1')).toBeInTheDocument()
    expect(screen.getByText('fin2')).toBeInTheDocument()
  })

  it('jumps into the list on h, and finishes the focused chat on x', async () => {
    renderList({ keyboard: true, query: '' })
    await screen.findByText('mine')
    const row = (id: string) => document.querySelector<HTMLAnchorElement>(`a[data-chat-row="${id}"]`)!
    fireEvent.keyDown(window, { key: 'h' })
    expect(document.activeElement).toBe(document.querySelectorAll('a[data-chat-row]')[0])
    row('mine').focus()
    fireEvent.keyDown(row('mine'), { key: 'x' })
    flushAction()
    await Promise.resolve()
    expect(vi.mocked(fetch).mock.calls.some(([url, init]) => String(url) === '/api/chats/mine/complete' && init?.method === 'POST')).toBe(true)
  })

  it('finishes the open chat on x while focus is outside the list', async () => {
    renderList({ keyboard: true, query: '' }, '/chat/mine')
    await screen.findByText('mine')
    fireEvent.keyDown(document.body, { key: 'x' })
    flushAction()
    await waitFor(() =>
      expect(vi.mocked(fetch).mock.calls.some(([url, init]) => String(url) === '/api/chats/mine/complete' && init?.method === 'POST')).toBe(true),
    )
  })

  it('gives gg, G and / to the list while a chat in it has focus', async () => {
    renderList({ keyboard: true, query: '' })
    await screen.findByText('mine')
    const rows = () => Array.from(document.querySelectorAll<HTMLAnchorElement>('a[data-chat-row]'))
    rows()[0].focus()
    fireEvent.keyDown(rows()[0], { key: 'G' })
    expect(document.activeElement).toBe(rows().at(-1))
    fireEvent.keyDown(document.activeElement!, { key: 'g' })
    fireEvent.keyDown(document.activeElement!, { key: 'g' })
    expect(document.activeElement).toBe(rows()[0])
    fireEvent.keyDown(rows()[0], { key: '/' })
    const box = screen.getByRole('textbox', { name: 'Filter chats' })
    fireEvent.change(box, { target: { value: 'shar' } })
    expect(rows().map((r) => r.dataset.chatRow)).toEqual(['shared'])
    fireEvent.keyDown(box, { key: 'Enter' })
    expect(screen.getByTestId('where')).toHaveTextContent('/chat/shared')
    expect(screen.queryByRole('textbox', { name: 'Filter chats' })).not.toBeInTheDocument()
  })

  it('puts each chat in the section its state names, and folds Earlier and Done', async () => {
    const old = new Date(Date.now() - 8 * 24 * 60 * 60 * 1000).toISOString()
    const mona = { who: 'Mona', what: 'review example-api#56' }
    extraChats = [
      chat('parent', { state: 'working' }),
      chat('kid', { parentChatId: 'parent', state: 'working' }),
      chat('review', { state: 'waiting', waitingOn: mona }),
      chat('shipped', { state: 'done' }),
      chat('stale', { lastActive: old, createdAt: old }),
    ]
    renderList({})
    const section = async (name: RegExp) => (await screen.findByRole('button', { name })).closest('.mb-2') as HTMLElement
    const working = await section(/^Working/)
    for (const id of ['parent', 'kid']) expect(within(working).getByText(id)).toBeInTheDocument()
    expect(within(await section(/^Open/)).getByText('mine')).toBeInTheDocument()
    const waiting = await section(/^Waiting/)
    expect(within(waiting).getByText('Mona · review example-api#56')).toBeInTheDocument()
    expect(within(waiting).getByTitle('Waiting on Mona: review example-api#56')).toBeInTheDocument()
    for (const [name, id] of [[/^Earlier/, 'stale'], [/^Done/, 'shipped']] as const) {
      expect(screen.getByRole('button', { name })).toHaveTextContent(/1$/)
      const toggle = screen.getByRole('button', { name })
      expect(toggle).toHaveAttribute('aria-expanded', 'false')
      expect(screen.queryByText(id)).not.toBeInTheDocument()
      fireEvent.click(toggle)
      // A folded section's rows come with the next read, which names it open.
      expect(await within(toggle.closest('.mb-2') as HTMLElement).findByText(id)).toBeInTheDocument()
    }
  })

  it.each([
    { name: 'on leave', release: (list: HTMLElement) => void fireEvent.pointerLeave(list) },
    { name: 'once the pointer rests', release: () => void vi.advanceTimersByTime(10_000) },
  ])('keeps every row in place while the pointer is over the list, and catches up $name', async ({ release }) => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      extraChats = [chat('busy', { state: 'working' }), chat('a'), chat('b')]
      const { client } = renderList({})
      await screen.findByText('busy')
      const order = () => [...document.querySelectorAll<HTMLElement>('a[data-chat-row]')].map((a) => a.dataset.chatId)
      const drawn = ['asking', 'busy', 'mine', 'shared', 'a', 'b']
      expect(order()).toEqual(drawn)
      const list = document.querySelector('[data-keyscope]') as HTMLElement
      fireEvent.pointerEnter(list)
      extraChats = [chat('fresh', ask), chat('b', { state: 'working' }), chat('a', ask), chat('busy')]
      await act(() => client.invalidateQueries())
      expect(order()).toEqual(drawn)
      act(() => release(list))
      await waitFor(() => expect(order()).toEqual(['asking', 'fresh', 'a', 'b', 'mine', 'shared', 'busy']))
    } finally {
      vi.useRealTimers()
    }
  })

  it('moves a chat marked done out from under the pointer at once', async () => {
    renderList({})
    const row = await screen.findByText('mine')
    fireEvent.pointerEnter(document.querySelector('[data-keyscope]') as HTMLElement)
    fireEvent.contextMenu(row)
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Mark as done' }))
    const open = screen.getByRole('button', { name: /^Open/ }).closest('[data-section]') as HTMLElement
    await waitFor(() => expect(within(open).queryByText('mine')).not.toBeInTheDocument())
    expect(screen.getByRole('button', { name: /^Done/ })).toHaveTextContent(/1$/)
  })

  it('reads a chat\'s pod off the chat itself, asleep and archived included', async () => {
    chatSessions = [{ ...asking, name: 'shared', phase: 'Sleeping', chats: undefined, pendingQuestions: undefined }]
    extraChats = [chat('reaped', { hostGone: true, createdAt: '2026-10-01T00:00:00Z' })]
    renderList({ compact: true })
    const shared = (await screen.findByText('shared')).closest('[data-part="chat-row"]') as HTMLElement
    expect(within(shared).getByLabelText('Sleeping')).toBeInTheDocument()
    const reaped = (await screen.findByText('reaped')).closest('[data-part="chat-row"]') as HTMLElement
    expect(within(reaped).getByLabelText('Archived')).toBeInTheDocument()
  })

  it('draws no search box of its own when the layout owns the query', async () => {
    renderList({ query: '' })
    await screen.findByText('mine')
    expect(screen.queryByPlaceholderText('Search chats')).not.toBeInTheDocument()
  })

  it('offers on right-click every action the row menu has, Share included', async () => {
    renderList({ query: '' })
    const row = await screen.findByText('mine')
    fireEvent.contextMenu(row)
    const menu = await screen.findByRole('menu')
    for (const name of ['Share…', 'Rename…', 'Fork chat', 'Transfer ownership', 'Delete chat']) {
      expect(within(menu).getByRole('menuitem', { name })).toBeInTheDocument()
    }
    fireEvent.click(within(menu).getByRole('menuitem', { name: 'Share…' }))
    expect(renderHook(() => useShareDialogChatId()).result.current).toBe('mine')
    act(() => closeShareDialog())
  })

  it('opens a submenu in the menu\'s place on a phone, where no room is left beside it', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query === '(max-width: 767px)',
      media: query,
      addEventListener() {},
      removeEventListener() {},
    }))
    renderList({ query: '' })
    fireEvent.contextMenu(await screen.findByText('mine'))
    const menu = await screen.findByRole('menu')
    fireEvent.click(within(menu).getByRole('menuitem', { name: 'Transfer ownership' }))
    expect(await within(menu).findByRole('menuitem', { name: 'No teammates found' })).toBeInTheDocument()
    expect(within(menu).queryByRole('menuitem', { name: 'Delete chat' })).not.toBeInTheDocument()
    fireEvent.click(within(menu).getByRole('menuitem', { name: 'Transfer ownership' }))
    expect(await within(menu).findByRole('menuitem', { name: 'Delete chat' })).toBeInTheDocument()
  })

  it('offers Fork on every chat its reader may prompt, shared or not', async () => {
    extraChats = [chat('watched', { ownerEmail: 'mona@example.com', viewOnly: true })]
    renderList({ query: '' })
    for (const [name, forks] of [['mine', true], ['shared', true], ['watched', false]] as const) {
      fireEvent.contextMenu(await screen.findByText(name))
      const menu = await screen.findByRole('menu')
      expect(!!within(menu).queryByRole('menuitem', { name: 'Fork chat' })).toBe(forks)
      fireEvent.keyDown(menu, { key: 'Escape' })
      await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument())
    }
  })

  it('marks a chat done from its row button, without opening it', async () => {
    renderList({ query: '' })
    const row = (await screen.findByText('mine')).closest('[data-part="chat-row"]') as HTMLElement
    fireEvent.click(within(row).getByRole('button', { name: 'Mark as done' }))
    expect(called('/api/chats/mine/complete', 'POST')).toBeUndefined()
    // The row moves to Done inside the undo window, before the server places it.
    await waitFor(() => expect(screen.getByRole('button', { name: /^Done/ })).toHaveTextContent('Done1'))
    const open = screen.getByRole('button', { name: /^Open/ }).closest('.mb-2') as HTMLElement
    expect(within(open).queryByText('mine')).not.toBeInTheDocument()
    flushAction()
    await waitFor(() => expect(called('/api/chats/mine/complete', 'POST')).toBeTruthy())
    expect(screen.getByTestId('where')).toHaveTextContent('/')
  })

  it('refreshes a still loading sidebar when completion commits after navigation', async () => {
    renderList({}, '/chat/mine')
    const row = (await screen.findByText('mine')).closest('[data-part="chat-row"]') as HTMLElement
    let completed = false
    const calls = stubFetchRoutes([
      { match: '/api/chats/mine/complete', respond: () => { completed = true } },
      { match: '/api/sidebar', respond: (url) => completed ? placeSidebar([chat('fresh')], url) : new Promise(() => {}) },
    ])
    fireEvent.click(within(row).getByRole('button', { name: 'Mark as done' }))
    await waitFor(() => expect(calls.some((c) => c.url.startsWith('/api/sidebar'))).toBe(true))
    act(() => flushAction())
    expect(await screen.findByText('fresh')).toBeInTheDocument()
    expect(screen.queryByText('mine')).toBeNull()
  })

  it('moves to the next chat in the list when the open one is marked done', async () => {
    extraChats = [chat('later')]
    renderList({ query: '' }, '/chat/mine')
    const row = (id: string) => (screen.getByText(id).closest('[data-part="chat-row"]') as HTMLElement)
    await screen.findByText('later')
    const order = Array.from(document.querySelectorAll<HTMLAnchorElement>('a[data-chat-row]')).map((a) => a.dataset.chatRow)
    const below = order[order.indexOf('mine') + 1]!
    fireEvent.click(within(row('mine')).getByRole('button', { name: 'Mark as done' }))
    expect(screen.getByTestId('where')).toHaveTextContent(`/chat/${below}`)
  })

  it('stays put when a chat other than the open one is marked done', async () => {
    renderList({ query: '' }, '/chat/asking')
    const row = (await screen.findByText('mine')).closest('[data-part="chat-row"]') as HTMLElement
    fireEvent.click(within(row).getByRole('button', { name: 'Mark as done' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/chat/asking')
  })

  it('puts the row buttons after the title, or before it with sliding switched on', async () => {
    renderList({ query: '' })
    const title = await screen.findByText('mine')
    const more = () => within(title.closest('[data-part="chat-row"]') as HTMLElement).getByRole('button', { name: /^More/ })
    expect(title.compareDocumentPosition(more()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    act(() => slideRowActions.set(true))
    expect(more().compareDocumentPosition(title) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('deletes at once with an undo, and only reaches the server once the undo is gone', async () => {
    renderList({ query: '' })
    fireEvent.contextMenu(await screen.findByText('mine'))
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Delete chat' }))
    await waitFor(() => expect(screen.queryByText('mine')).not.toBeInTheDocument())
    fireEvent.click(screen.getByRole('button', { name: /^Undo: Deleted/ }))
    expect(await screen.findByText('mine')).toBeInTheDocument()

    fireEvent.contextMenu(screen.getByText('mine'))
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Delete chat' }))
    expect(called('/api/chats/mine', 'DELETE')).toBeUndefined()
    flushAction()
    await waitFor(() => expect(called('/api/chats/mine', 'DELETE')).toBeTruthy())

  })

  it.each([
    { name: 'a shared chat', id: 'shared', extra: [], hover: false },
    { name: 'a shared chat with its owner\'s sub-chat', id: 'shared', extra: [chat('sub', { ownerEmail: 'mona@example.com', parentChatId: 'shared' })], hover: false },
    { name: 'a working chat under the pointer', id: 'busy', extra: [chat('busy', { state: 'working', ownerEmail: 'mona@example.com' })], hover: true },
  ])('keeps $name gone while and after the server removes it', async ({ id, extra, hover }) => {
    extraChats = extra
    renderList({ query: '' })
    const title = await screen.findByText(id)
    if (hover) fireEvent.pointerEnter(title.closest('[data-keyscope]')!)
    let answer = () => {}
    const served = vi.mocked(fetch).getMockImplementation()!
    // The removal answers late and every later sidebar read never does, so only the client's own state counts.
    vi.mocked(fetch).mockImplementation((url, init) =>
      init?.method === 'DELETE'
        ? new Promise((resolve) => (answer = () => resolve(new Response(null, { status: 204 }))))
        : String(url).includes('/api/sidebar') ? new Promise(() => {}) : served(url, init),
    )
    fireEvent.contextMenu(title)
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Remove from my list' }))
    const rows = () => [id, ...extra.map((c) => c.id)].filter((x) => document.querySelector(`a[data-chat-id="${x}"]`))
    await waitFor(() => expect(rows()).toEqual([]))
    act(() => flushAction())
    await waitFor(() => expect(called(`/api/chats/${id}/list`, 'DELETE')).toBeTruthy())
    expect(rows()).toEqual([])
    await act(async () => {
      answer()
      await new Promise((r) => setTimeout(r, 50))
    })
    expect(rows()).toEqual([])
  })

  it('renames a chat in its row', async () => {
    renderList({ query: '' })
    fireEvent.contextMenu(await screen.findByText('mine'))
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Rename…' }))
    const input = await screen.findByRole('textbox', { name: 'Chat title' })
    fireEvent.change(input, { target: { value: 'Better name' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(called('/api/chats/mine', 'PATCH')?.[1]?.body).toBe(JSON.stringify({ title: 'Better name' })))
    expect(screen.queryByRole('textbox', { name: 'Chat title' })).not.toBeInTheDocument()
  })

  it('selects chats and finishes them together', async () => {
    renderList({ query: '' })
    await screen.findByText('mine')
    fireEvent.click(screen.getByText('mine'), { shiftKey: true })
    fireEvent.click(screen.getByText('asking'), { shiftKey: true })
    const bar = screen.getByRole('toolbar', { name: /selected/ })
    expect(bar).toHaveTextContent('2 selected')
    expect(screen.getByTestId('where')).toHaveTextContent('/')
    fireEvent.click(within(bar).getByRole('button', { name: 'Done' }))
    flushAction()
    await waitFor(() => expect(called('/api/chats/mine/complete', 'POST')).toBeTruthy())
    expect(called('/api/chats/asking/complete', 'POST')).toBeTruthy()
    expect(screen.queryByRole('toolbar')).not.toBeInTheDocument()
  })

  it.each([
    { name: 'ctrl-click picks single chats', at: '/', clicks: [['a', { ctrlKey: true }], ['c', { ctrlKey: true }]], picked: ['a', 'c'] },
    { name: '⌘-click takes a chat back out', at: '/', clicks: [['a', { metaKey: true }], ['b', { metaKey: true }], ['a', { metaKey: true }]], picked: ['b'] },
    { name: 'shift-click ranges from the last pick', at: '/', clicks: [['a', { ctrlKey: true }], ['c', { shiftKey: true }]], picked: ['a', 'b', 'c'] },
    { name: 'a first shift-click ranges from the open chat', at: '/chat/a', clicks: [['c', { shiftKey: true }]], picked: ['a', 'b', 'c'] },
  ] as const)('$name', async ({ at, clicks, picked }) => {
    extraChats = ['a', 'b', 'c'].map((id) => chat(id, { ownerEmail: 'mona@example.com' }))
    renderList({ query: '' }, at)
    await screen.findByText('a')
    for (const [id, keys] of clicks) fireEvent.click(screen.getByText(id), keys)
    const on = Array.from(document.querySelectorAll('a[data-chat-row][data-selected]')).map((a) => (a as HTMLElement).dataset.chatId)
    expect(on).toEqual(picked)
    fireEvent.click(screen.getByRole('button', { name: 'Remove from my list' }))
    act(() => flushAction())
    await waitFor(() => expect(called(`/api/chats/${picked.at(-1)}/list`, 'DELETE')).toBeTruthy())
  })

  it('runs any row action from the . palette by its words', async () => {
    renderList({ keyboard: true, query: '' })
    await screen.findByText('mine')
    const row = document.querySelector<HTMLAnchorElement>('a[data-chat-row="mine"]')!
    row.focus()
    fireEvent.keyDown(row, { key: '.' })
    const input = await screen.findByRole('combobox')
    expect(screen.getByText(/Actions for/)).toHaveTextContent('Actions for mine')
    fireEvent.change(input, { target: { value: 'rename' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(await screen.findByRole('textbox', { name: 'Chat title' })).toHaveValue('mine')
  })

  it('locates the open chat inside a folded section and hides the button once it is in view', async () => {
    localStorage.clear()
    extraChats = [chat('old', { state: 'done' }), chat('oldkid', { state: 'done', parentChatId: 'old' })]
    renderList({}, '/chat/oldkid')
    await screen.findByText('mine')
    expect(document.querySelector('a[data-chat-row="oldkid"]')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Locate chat' }))
    await waitFor(() => expect(document.querySelector('a[data-chat-row="oldkid"]')).not.toBeNull())
    expect(screen.queryByRole('button', { name: 'Locate chat' })).not.toBeInTheDocument()
  })

  it('locates a chat opened from outside the list, e.g. from search', async () => {
    localStorage.clear()
    extraChats = [chat('old', { state: 'done' }), chat('oldkid', { state: 'done', parentChatId: 'old' })]
    renderList({}, '/chat/mine')
    await screen.findByText('mine')
    expect(document.querySelector('a[data-chat-row="oldkid"]')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'go' }))
    await waitFor(() => expect(document.querySelector('a[data-chat-row="oldkid"]')).not.toBeNull())
  })
})
