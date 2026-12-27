import { act, fireEvent, screen } from '@testing-library/react'
import '@/modules/install'
import { MemoryRouter, Route, Routes, useNavigate, useParams } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { NewChat } from '@/components/chat/NewChat'
import { ChatPage } from '@/pages/ChatPage'
import { isStartingRoute } from '@/lib/startingChats'
import { stubFetch, stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'

// off drops every contributed agent, as a deployment with no harness module on.
const harnesses = vi.hoisted(() => ({ off: false }))
vi.mock('@/modules/slots', async (load) => {
  const slots = await load<typeof import('@/modules/slots')>()
  let without: ReturnType<typeof slots.contributors> | undefined
  return {
    ...slots,
    contributors: () => (harnesses.off ? (without ??= slots.contributors().map((c) => ({ ...c, agents: undefined }))) : slots.contributors()),
  }
})

async function press(key: string, target: Element = document.activeElement ?? document.body) {
  await act(async () => {
    fireEvent.keyDown(target, { key })
  })
}

describe('NewChat', () => {
  it('leaves the message box on Esc and comes back on i or c, like a chat does', async () => {
    stubFetch([])
    renderWithProviders(
      <MemoryRouter>
        <NewChat />
      </MemoryRouter>,
    )
    const box = screen.getByPlaceholderText(/Investigate why/)
    expect(document.activeElement).toBe(box)
    expect(screen.getByText('INSERT')).toBeTruthy()
    const line = () => document.querySelector('[data-part="mode-line"]')?.textContent ?? ''
    expect(line()).toContain('⏎start')
    expect(line()).toContain('⇧⏎newline')
    expect(line()).not.toContain('suggestion')

    await press('Escape')
    expect(document.activeElement).not.toBe(box)
    expect(screen.getByText('NORMAL')).toBeTruthy()
    expect(line()).not.toContain('start')

    await press('i')
    expect(document.activeElement).toBe(box)

    await press('Escape')
    await press('c')
    expect(document.activeElement).toBe(box)
  })

  it('shows an empty-state notice and disables starting when no agent harness module is enabled', () => {
    stubFetch([])
    harnesses.off = true
    try {
      renderWithProviders(
        <MemoryRouter>
          <NewChat />
        </MemoryRouter>,
      )
      expect(screen.getByRole('status').textContent).toContain('No agent harness is enabled.')
      expect(screen.getByRole('status').textContent).toContain('modules.<id>.enabled=true')
      const box = screen.getByPlaceholderText(/Investigate why/)
      fireEvent.change(box, { target: { value: 'hello' } })
      expect((screen.getByLabelText('Start chat') as HTMLButtonElement).disabled).toBe(true)
    } finally {
      harnesses.off = false
    }
  })
})

describe('NewChat start', () => {
  type Pending = { resolve: (r: Response) => void }
  const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

  // Holds POST /api/sessions open until the test answers it; every other read gets the chat or {}.
  function stubStart() {
    const post: Pending & { body?: Record<string, unknown> } = { resolve: () => {} }
    const posted = new Promise<Response>((resolve) => (post.resolve = resolve))
    stubFetchRoutes([
      {
        match: (url, init) => url.endsWith('/api/sessions') && init?.method === 'POST',
        respond: (_url, init) => {
          post.body = JSON.parse(String(init?.body))
          return posted
        },
      },
      {
        match: (url) => url.endsWith('/api/chats/session-abc'),
        body: { id: 'c1', source: 'dashboard', vessel: 'session-abc', createdAt: '2026-10-20T10:00:00Z' },
      },
    ])
    return post
  }

  // The created chat stands in for its full conversation, which jsdom can't mount.
  function ChatRoute() {
    const { chatId } = useParams()
    const navigate = useNavigate()
    if (isStartingRoute(chatId)) return <ChatPage />
    return (
      <>
        <p>opened {chatId}</p>
        <button onClick={() => navigate(-1)}>back</button>
      </>
    )
  }

  function renderApp(entries = ['/']) {
    return renderWithProviders(
      <MemoryRouter initialEntries={entries} initialIndex={entries.length - 1}>
        <Routes>
          <Route path="/" element={<NewChat />} />
          <Route path="/chat/:chatId" element={<ChatRoute />} />
        </Routes>
      </MemoryRouter>,
    )
  }

  function send(text: string) {
    const box = screen.getByPlaceholderText(/Investigate why/)
    fireEvent.change(box, { target: { value: text } })
    fireEvent.keyDown(box, { key: 'Enter' })
  }

  it('opens the chat before the gateway answers, then moves to the created one', async () => {
    const post = stubStart()
    renderApp()
    send('fix the flaky deploy')

    expect(await screen.findByText('Starting your vessel')).toBeTruthy()
    expect(screen.getAllByText('fix the flaky deploy').length).toBeGreaterThan(0)

    expect(post.body?.harness).toBe('claude')

    await act(async () => post.resolve(json({ name: 'session-abc', phase: 'Running', mode: 'cli', createdAt: '' }, 201)))
    expect(await screen.findByText('opened session-abc')).toBeTruthy()
  })

  it('goes Back past the composer to the chat before it', async () => {
    const post = stubStart()
    renderApp(['/chat/earlier', '/'])
    send('fix the flaky deploy')
    await act(async () => post.resolve(json({ name: 'session-abc', phase: 'Running', mode: 'cli', createdAt: '' }, 201)))
    await screen.findByText('opened session-abc')

    fireEvent.click(screen.getByText('back'))
    expect(await screen.findByText('opened earlier')).toBeTruthy()
  })

  it('persists draft.new, clears it on submit, and restores prompt and images when start fails', async () => {
    const post = stubStart()
    renderApp()
    const input = screen.getByPlaceholderText(/Investigate why/)
    fireEvent.change(input, { target: { value: 'fix the flaky deploy' } })
    expect(localStorage.getItem('poseidon.draft.new')).toBe('fix the flaky deploy')

    fireEvent.keyDown(input, { key: 'Enter' })
    expect(localStorage.getItem('poseidon.draft.new')).toBeNull()
    await screen.findByText('Starting your vessel')

    await act(async () => post.resolve(json({ error: 'boom' }, 500)))
    const box = await screen.findByPlaceholderText(/Investigate why/)
    expect((box as HTMLTextAreaElement).value).toBe('fix the flaky deploy')
    expect(localStorage.getItem('poseidon.draft.new')).toBe('fix the flaky deploy')
    expect(screen.getByText('Failed to start chat — please try again.')).toBeTruthy()
  })
})
