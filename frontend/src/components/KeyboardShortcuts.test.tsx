import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { Link, MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { flash, useKeyCommand, vimKeys } from '@/lib/keymap'
import { GlobalKeys } from './GlobalKeys'
import { KeyFeedback } from './KeyFeedback'
import { KeyboardShortcuts } from './KeyboardShortcuts'

function ChatListKeys() {
  useKeyCommand('chats.next', () => {})
  return null
}

function Where() {
  return <span data-testid="where">{useLocation().pathname}</span>
}

function renderKeys(path = '/') {
  render(
    <QueryClientProvider client={new QueryClient()}>
    <MemoryRouter initialEntries={['/inbox', path]} initialIndex={1}>
      <GlobalKeys />
      <KeyboardShortcuts />
      <KeyFeedback />
      <ChatListKeys />
      <Routes>
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>
    </QueryClientProvider>,
  )
}

afterEach(() => vimKeys.set(true))

describe('keyboard shortcuts', () => {
  it('open on ?, explain each group, and dim keys nothing on the page handles', async () => {
    renderKeys()
    fireEvent.keyDown(window, { key: '?' })
    const sheet = await screen.findByRole('dialog', { name: 'Keyboard shortcuts' })
    expect(within(sheet).getByText(/puts a cursor on a message/)).toBeInTheDocument()
    expect(within(sheet).getByText('Focus the next chat').closest('li')).not.toHaveAttribute('title')
    const first = within(sheet).getByText('Cursor to the first message').closest('li')!
    expect(first).toHaveAttribute('title', 'Nothing on this page uses it')
    expect(Array.from(first.querySelectorAll('kbd'), (k) => k.textContent)).toEqual(['g', 'g'])
  })

  it('point at Settings › Keyboard while the vim keys are off', async () => {
    vimKeys.set(false)
    renderKeys()
    fireEvent.keyDown(window, { key: '?' })
    const sheet = await screen.findByRole('dialog', { name: 'Keyboard shortcuts' })
    expect(within(sheet).queryByText('Cursor to the first message')).not.toBeInTheDocument()
    fireEvent.click(within(sheet).getByRole('link', { name: 'Switch on' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/settings/keyboard')
  })

  it('list what can follow g, and go where the letter says', () => {
    renderKeys('/board')
    fireEvent.keyDown(window, { key: 'g' })
    const popup = screen.getByRole('status')
    expect(within(popup).getByText('Inbox')).toBeInTheDocument()
    expect(within(popup).getByText('Settings')).toBeInTheDocument()
    fireEvent.keyDown(window, { key: 's' })
    expect(screen.getByTestId('where')).toHaveTextContent('/settings')
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  it('go back to the last chat on g c', () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={['/chat/session-a']}>
        <GlobalKeys />
        <KeyFeedback />
        <Routes>
          <Route path="*" element={<><Where /><Link to="/inbox">inbox</Link></>} />
        </Routes>
      </MemoryRouter>
      </QueryClientProvider>,
    )
    fireEvent.click(screen.getByRole('link', { name: 'inbox' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/inbox')
    fireEvent.keyDown(window, { key: 'g' })
    expect(within(screen.getByRole('status')).getByText('Chats: the last one you had open')).toBeInTheDocument()
    fireEvent.keyDown(window, { key: 'c' })
    expect(screen.getByTestId('where')).toHaveTextContent('/chat/session-a')
  })

  it('go back on H and forward on L', () => {
    renderKeys('/board')
    fireEvent.keyDown(window, { key: 'H' })
    expect(screen.getByTestId('where')).toHaveTextContent('/inbox')
    fireEvent.keyDown(window, { key: 'L' })
    expect(screen.getByTestId('where')).toHaveTextContent('/board')
  })

  it('copy the page link on y when no message is under the cursor, and say so', async () => {
    const writeText = vi.fn(() => Promise.resolve())
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    renderKeys()
    fireEvent.keyDown(window, { key: 'y' })
    expect(writeText).toHaveBeenCalledWith(window.location.href)
    expect(await screen.findByText('Copied the link to this page')).toBeInTheDocument()
  })

  it('let a flash fade on its own', () => {
    vi.useFakeTimers()
    renderKeys()
    act(() => flash('Pinned'))
    expect(screen.getByRole('status')).toHaveTextContent('Pinned')
    act(() => vi.advanceTimersByTime(2000))
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
    vi.useRealTimers()
  })
})
