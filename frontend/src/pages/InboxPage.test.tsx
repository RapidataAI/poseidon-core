import { afterEach, describe, expect, it, vi } from 'vitest'
import '@/modules/install'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { flushAction, undoAll } from '@/lib/pendingAction'
import { renderWithProviders } from '@/test/utils'
import type { InboxResponse } from '@/api/types'
import { UndoToast } from '@/components/UndoToast'
import { InboxPage } from './InboxPage'

const ME = { id: 'user-me', email: 'me@example.com', name: 'Me' }

function serve(inbox: InboxResponse, refuse?: string) {
  const posts: string[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split('?')[0]
      if (init?.method === 'POST') posts.push(path)
      if (init?.method === 'DELETE') posts.push(`DELETE ${path}`)
      if (refuse && init?.method === 'POST') return new Response(JSON.stringify({ error: 'decided', message: refuse }), { status: 409 })
      const body = path === '/api/auth/user' ? ME : path === '/api/inbox' ? inbox : path === '/api/chats' ? { items: [] } : {}
      return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }),
  )
  return posts
}

function headings() {
  return screen.getAllByRole('heading', { level: 2 }).map((h) => h.textContent)
}

afterEach(() => {
  undoAll()
  vi.unstubAllGlobals()
})

describe('InboxPage', () => {
  it('falls back to the external PR link and a Chat shortcut when no PR module handles draft_pr', async () => {
    serve({
      owner: ME.id,
      buckets: {
        draftPrs: [{ kind: 'draft_pr', title: 'Raise the cap', vessel: 'session-a', repo: 'o/r', number: 7, url: 'https://github.com/o/r/pull/7' }],
      },
      counts: { draft_pr: 1 },
    })
    renderWithProviders(<MemoryRouter><InboxPage /></MemoryRouter>)
    const draft = (await screen.findByText('Raise the cap')).closest('a')!
    expect(draft.getAttribute('href')).toBe('https://github.com/o/r/pull/7')
    expect(draft.getAttribute('target')).toBe('_blank')
    expect(screen.getByRole('link', { name: 'Chat' })).toHaveAttribute('href', '/chat/session-a')
  })

  it('leaves out the section of a module that is off', async () => {
    serve({ owner: ME.id, buckets: { approvals: [{ kind: 'approval', title: 'Split it', vessel: 'session-a' }] }, counts: { approval: 1 } })
    renderWithProviders(<MemoryRouter><InboxPage /></MemoryRouter>)
    await screen.findByText('Split it')
    expect(headings()).toEqual(['Decomposition approvals'])
  })

  it('shares a chat with, or declines, whoever asked for access', async () => {
    const ask = { kind: 'access_request', title: 'Secret plans', chatId: 'c-1', author: 'bob@example.com', authorId: 'user-bob', reason: 'Bob asked to open this chat' }
    const posts = serve({ owner: ME.id, buckets: { accessRequests: [ask] }, counts: { access_request: 1 } })
    renderWithProviders(<MemoryRouter><InboxPage /></MemoryRouter>)
    const row = (await screen.findByText('Secret plans')).closest('li')!
    expect(within(row).getByRole('link')).toHaveAttribute('href', '/chat/c-1')
    await waitFor(() => expect(within(row).getByRole('button', { name: 'Share' })).toBeEnabled())
    fireEvent.click(within(row).getByRole('button', { name: 'Share' }))
    expect(screen.queryByText('Secret plans')).toBeNull()
    undoAll()
    const back = (await screen.findByText('Secret plans')).closest('li')!
    fireEvent.click(within(back).getByRole('button', { name: 'Decline' }))
    flushAction()
    await waitFor(() => expect(posts).toContain('DELETE /api/chats/c-1/access-request/user-bob'))
    expect(posts).not.toContain('/api/chats/c-1/shares')
  })

  it('says why an action failed once its undo window closed, and brings the row back', async () => {
    const ask = { kind: 'access_request', title: 'Secret plans', chatId: 'c-1', author: 'bob@example.com', authorId: 'user-bob', reason: 'Bob asked to open this chat' }
    serve({ owner: ME.id, buckets: { accessRequests: [ask] }, counts: { access_request: 1 } }, 'already decided')
    renderWithProviders(<MemoryRouter><InboxPage /><UndoToast /></MemoryRouter>)
    const button = await screen.findByRole('button', { name: 'Share' })
    await waitFor(() => expect(button).toBeEnabled())
    fireEvent.click(button)
    flushAction()
    expect(await screen.findByText('already decided')).toBeVisible()
    expect(await screen.findByRole('button', { name: 'Share' })).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss: Shared “Secret plans”' }))
    expect(screen.queryByText('already decided')).toBeNull()
  })
})
