import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { flushAction } from '@/lib/pendingAction'
import { MemoryPanel } from './MemoryPanel'

const memory = {
  pack: 'memory/riley',
  rev: 3,
  files: [
    { path: 'role.md', body: 'Riley is a **frontend** engineer.' },
    { path: 'MEMORY.md', body: '- [Role](role.md)' },
  ],
}

function json(body: unknown, status = 200) {
  return Promise.resolve(new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }))
}

type Call = { url: string; method: string; body?: unknown }

function mount(handle: (c: Call) => Promise<Response> | undefined) {
  const calls: Call[] = []
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    const c: Call = { url: String(input), method: init?.method ?? 'GET', body: init?.body ? JSON.parse(String(init.body)) : undefined }
    calls.push(c)
    return handle(c) ?? json(memory)
  })
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryPanel />
    </QueryClientProvider>,
  )
  return calls
}

afterEach(() => vi.restoreAllMocks())

describe('MemoryPanel', () => {
  it('lists MEMORY.md first and renders each memory', async () => {
    mount(() => undefined)
    await screen.findByText('2 files · r3')
    const paths = screen.getAllByText(/\.md$/).map((e) => e.textContent)
    expect(paths).toEqual(['MEMORY.md', 'role.md'])
    expect(screen.getByText('frontend').tagName).toBe('STRONG')
  })

  it('saves an edit and deletes a file as revisions', async () => {
    const calls = mount((c) => (c.method !== 'GET' ? json({ ...memory, rev: 4 }) : undefined))
    fireEvent.click(await screen.findByLabelText('Edit role.md'))
    fireEvent.change(screen.getByLabelText('Memory content'), { target: { value: 'Backend now.' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ url: '/api/memory/files/role.md', body: { body: 'Backend now.' } })

    fireEvent.click(screen.getByLabelText('Delete MEMORY.md'))
    expect(screen.queryByLabelText('Delete MEMORY.md')).toBeNull()
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false)
    flushAction()
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE')).toBe(true))
    expect(calls.find((c) => c.method === 'DELETE')?.url).toBe('/api/memory/files/MEMORY.md')
  })

  it('reverts through the memory endpoint, not the pack publish', async () => {
    const calls = mount((c) => {
      if (c.url === '/api/packs/memory/riley/revisions')
        return json([
          { pack: 'memory/riley', rev: 3, state: 'live', authorEmail: 'riley@example.com', authorKind: 'agent', message: 'memory sync: -role.md', sha256: '', createdAt: '2026-10-09T08:00:00Z' },
          { pack: 'memory/riley', rev: 2, state: 'live', authorEmail: 'riley@example.com', authorKind: 'agent', message: 'memory sync: +role.md', sha256: '', createdAt: '2026-10-09T07:00:00Z' },
        ])
      if (c.url.startsWith('/api/packs/memory/riley/revisions/'))
        return json({ revision: { pack: 'memory/riley', rev: 2, state: 'live', authorEmail: 'x', authorKind: 'agent', message: 'memory sync: +role.md', sha256: '', createdAt: '' }, files: [] })
      if (c.url === '/api/memory/revert') return json({ ...memory, rev: 4 })
      return undefined
    })
    fireEvent.click(await screen.findByRole('button', { name: /History/ }))
    fireEvent.click(await screen.findByText('memory sync: +role.md'))
    fireEvent.click(await screen.findByRole('button', { name: 'Revert to this' }))
    await waitFor(() => expect(calls.find((c) => c.url === '/api/memory/revert')).toMatchObject({ method: 'POST', body: { rev: 2 } }))
    expect(calls.some((c) => c.url.endsWith('/revert') && c.url.startsWith('/api/packs/'))).toBe(false)
  })
})
