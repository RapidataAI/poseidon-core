import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { UndoToast } from '@/components/UndoToast'
import { flushAction, undoAll } from '@/lib/pendingAction'
import { renderWithProviders } from '@/test/utils'
import { LessonsPanel } from './LessonsPanel'

const base = { target: 'org', since: '2026-12-20T10:00:00Z', holders: 2, helped: 0, off: 0, wrong: 0 }
const lessons = [
  { ...base, id: 1, body: 'Rebase first', status: 'live', trigger: 'gh pr checks', helped: 3 },
  { ...base, id: 2, body: 'Use node', status: 'retired', reason: 'agents that were shown it found it wrong' },
]

function mount(canDecide: boolean) {
  const posts: string[] = []
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    const url = String(input)
    if (init?.method === 'POST') posts.push(url)
    const body = url.endsWith('/all') ? { canDismiss: canDecide, canPromote: canDecide, lessons } : url.endsWith('/promote') ? { id: 1, chatId: 'c-9' } : { share: true }
    return Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }))
  })
  renderWithProviders(<MemoryRouter><LessonsPanel /><UndoToast /></MemoryRouter>)
  return posts
}

afterEach(() => {
  undoAll()
  vi.restoreAllMocks()
})

describe('LessonsPanel', () => {
  it('shows how live lessons do, keeps the rest folded, and offers no decision to who cannot take one', async () => {
    mount(false)
    expect(await screen.findByText('Rebase first')).toBeVisible()
    expect(screen.getByText(/2 people learned it · helped 3 · unrelated 0 · wrong 0/)).toBeVisible()
    expect(screen.queryByText('Use node')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: /Left on their own/ }))
    expect(screen.getByText('agents that were shown it found it wrong')).toBeVisible()
    expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull()
  })

  it('promotes after the undo window and links the chat that opened', async () => {
    const posts = mount(true)
    fireEvent.click(await screen.findByRole('button', { name: 'Promote' }))
    expect(screen.queryByText('Rebase first')).toBeNull()
    expect(posts).toEqual([])
    flushAction()
    expect(await screen.findByRole('link', { name: 'Open chat' })).toHaveAttribute('href', '/chat/c-9')
    await waitFor(() => expect(posts).toEqual(['/api/memory/lessons/1/promote']))
  })
})
