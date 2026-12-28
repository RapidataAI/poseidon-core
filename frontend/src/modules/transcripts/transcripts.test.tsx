import { expect, it } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { ApiError } from '@/api/client'
import { useChat, useRemoveChatsLater, useSession } from '@/api/hooks'
import type { Chat } from '@/api/types'
import { chatHostGone, spawning } from '@/lib/chat'
import { flushAction } from '@/lib/pendingAction'
import { stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { RestoreChatCard, RestoreChatSection } from './RestoreChatCard'

const CHAT: Chat = { id: 'c1', source: 'dashboard', vessel: 'session-a', createdAt: '2026-10-01T10:00:00Z' }

function serve() {
  return stubFetchRoutes([
    { match: (_u, init) => init?.method === 'POST', body: { vessel: 'session-new', chatId: 'c2' } },
    { match: () => true, body: { snapshot: { updatedAt: '2026-10-05T10:00:00Z', size: 10, harness: 'claude' }, restorable: true } },
  ])
}

it('asks nothing while the host of your own chat is live', () => {
  const calls = serve()
  renderWithProviders(
    <MemoryRouter>
      <RestoreChatCard chat={CHAT} sessionKey="" />
    </MemoryRouter>,
  )
  expect(calls).toEqual([])
})

// Someone else's live chat: a viewer gets the card and the panel's button; a collaborator forks in place.
it('offers a fork of a live chat that is not yours only to its viewer', async () => {
  serve()
  const theirs: Chat = { ...CHAT, ownerEmail: 'ana@example.com' }
  renderWithProviders(
    <MemoryRouter>
      <RestoreChatCard chat={{ ...theirs, viewOnly: true }} sessionKey="" />
      <RestoreChatSection chat={{ ...theirs, viewOnly: true }} sessionKey="" />
      <RestoreChatCard chat={theirs} sessionKey="" />
      <RestoreChatSection chat={theirs} sessionKey="" />
    </MemoryRouter>,
  )
  await waitFor(() => expect(screen.getAllByRole('button', { name: 'Fork into my session' })).toHaveLength(2))
})

// A chat its owner deleted is the common case: they delete vessels to free their volumes.
it('offers a deleted chat the restore in the transcript and the details panel', async () => {
  serve()
  renderWithProviders(
    <MemoryRouter>
      <RestoreChatCard chat={CHAT} sessionKey="" gone="deleted" />
      <RestoreChatSection chat={CHAT} sessionKey="" gone="deleted" />
    </MemoryRouter>,
  )
  await waitFor(() => expect(screen.getAllByRole('button', { name: 'Restore chat' })).toHaveLength(2))
})

// A chat no snapshot holds still comes back, from its recorded messages, and says what the agent lacks.
it('offers a chat without a snapshot the restore from its messages', async () => {
  stubFetchRoutes([{ match: () => true, body: { snapshot: null, restorable: true, pending: false, fromMessages: true } }])
  renderWithProviders(
    <MemoryRouter>
      <RestoreChatCard chat={CHAT} sessionKey="" gone="deleted" />
    </MemoryRouter>,
  )
  await waitFor(() => expect(screen.getByRole('button', { name: 'Restore chat' })).toBeTruthy())
  expect(screen.getByText(/reads the messages here, not its tool calls/)).toBeTruthy()
})

it('restores a reaped chat and opens the new one', async () => {
  const calls = serve()
  renderWithProviders(
    <MemoryRouter initialEntries={['/chat/session-a']}>
      <Routes>
        <Route path="/chat/session-a" element={<RestoreChatCard chat={CHAT} sessionKey="" gone="reaped" />} />
        <Route path="/chat/session-new" element={<p>new chat</p>} />
      </Routes>
    </MemoryRouter>,
  )
  fireEvent.click(await screen.findByRole('button', { name: 'Restore chat' }))
  expect(await screen.findByText('new chat')).toBeInTheDocument()
  await waitFor(() => expect(calls.map((c) => `${c.method} ${c.url}`)).toContain('POST /api/transcripts/chats/c1/restore'))
})

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

// The slice of ChatPage a chat's gone state and offer hang off: its record, its vessel, the card.
function ChatSlice({ id }: { id: string }) {
  const { data: chat } = useChat(id)
  const session = useSession(chat?.vessel, { spawning: spawning(chat) })
  const removeLater = useRemoveChatsLater()
  if (!chat) return null
  const gone = chatHostGone(chat, session.error instanceof ApiError && session.error.status === 404)
  return (
    <>
      <p>{gone ?? `live ${session.data?.phase ?? 'starting'}`}</p>
      <button onClick={() => { removeLater([{ id: chat.id, shared: false, hides: [chat.id] }], 'Deleted'); flushAction() }}>Delete</button>
      <RestoreChatCard chat={chat} sessionKey="" gone={gone} />
    </>
  )
}

// Deleting tears the vessel down after the chat is archived: the first answer is not yet
// restorable, and the card appears once teardown ends, with no reload.
it('shows the restore card after a delete without a reload', async () => {
  let archived = false
  let statusCalls = 0
  stubFetchRoutes(
    [
      {
        match: (_u, init) => init?.method === 'DELETE',
        respond: () => {
          archived = true
          return new Response(null, { status: 204 })
        },
      },
      { match: (u) => u.endsWith('/api/chats/c1'), respond: () => ({ ...CHAT, archived }) },
      {
        match: '/api/transcripts/',
        respond: () => {
          statusCalls++
          return { snapshot: { updatedAt: CHAT.createdAt, size: 10, harness: 'claude' }, restorable: statusCalls > 1, pending: statusCalls <= 1 }
        },
      },
      { match: '/api/sessions/session-a', respond: () => (archived ? json({}, 404) : { name: 'session-a', phase: 'Sleeping' }) },
    ],
    { items: [] },
  )
  renderWithProviders(
    <MemoryRouter>
      <ChatSlice id="c1" />
    </MemoryRouter>,
  )
  fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
  expect(await screen.findByText('deleted')).toBeInTheDocument()
  expect(await screen.findByRole('button', { name: 'Restore chat' }, { timeout: 5000 })).toBeInTheDocument()
})

// The new chat exists before its vessel does: it stays live while the vessel 404s, and the old
// chat asks for its offer again.
it('lands a restore on a live chat without a reload', async () => {
  let sessionCalls = 0
  const calls = stubFetchRoutes(
    [
      { match: (_u, init) => init?.method === 'POST', body: { vessel: 'session-new', chatId: 'c2' }, status: 201 },
      { match: (u) => u.endsWith('/api/chats/session-new'), respond: () => ({ id: 'c2', source: 'dashboard', vessel: 'session-new', createdAt: new Date().toISOString() }) },
      {
        match: '/api/sessions/session-new',
        respond: () => (++sessionCalls < 2 ? json({ error: 'not_found' }, 404) : { name: 'session-new', phase: 'Running' }),
      },
    ],
    { snapshot: { updatedAt: CHAT.createdAt, size: 10, harness: 'claude' }, restorable: true },
  )
  renderWithProviders(
    <MemoryRouter initialEntries={['/chat/session-a']}>
      <Routes>
        <Route path="/chat/session-a" element={<RestoreChatCard chat={CHAT} sessionKey="" gone="reaped" />} />
        <Route path="/chat/session-new" element={<ChatSlice id="session-new" />} />
      </Routes>
    </MemoryRouter>,
  )
  fireEvent.click(await screen.findByRole('button', { name: 'Restore chat' }))
  expect(await screen.findByText('live Running', {}, { timeout: 5000 })).toBeInTheDocument()
  expect(screen.queryByText('reaped')).not.toBeInTheDocument()
  const status = calls.filter((c) => `${c.method} ${c.url}` === 'GET /api/transcripts/chats/c1')
  expect(status.length).toBeGreaterThan(1)
})
