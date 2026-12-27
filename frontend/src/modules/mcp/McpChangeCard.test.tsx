import { describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { flushAction } from '@/lib/pendingAction'
import { renderWithProviders } from '@/test/utils'
import { McpChangeCard } from './McpChangeCard'
import type { McpChangeSet } from './types'

const ARGS = '{"presentationId":"p1",  "title":"Q3 review — final"}'

const overlay: McpChangeSet = {
  id: 7,
  vesselName: 'session-x',
  ownerId: 'u-riley',
  ownerEmail: 'riley@example.com',
  serverId: 'gslides',
  serverTitle: 'Google Slides',
  state: 'pending',
  summary: 'Retitle the Q3 deck',
  callCount: 1,
  createdAt: '2026-10-14T09:00:00Z',
  expiresAt: '2099-10-15T09:00:00Z',
}

const detail: McpChangeSet = {
  ...overlay,
  sha256: 'abc123',
  calls: [{ seq: 1, tool: 'update_presentation', toolTitle: 'Update presentation', arguments: ARGS, executed: false }],
  publishes: {
    host: 'poseidon.example.com',
    minutes: 3,
    images: ['/dump/_staged/riley@example.com/a.png?publish=1&g=1'],
    files: ['/dump/_staged/riley@example.com/r%20q.pdf?publish=1&g=1'],
  },
}

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

function stubGateway(me: string) {
  const fetchSpy = vi.fn(async (url: string, init?: RequestInit) => {
    if (url === '/api/auth/user') return respond({ id: me === overlay.ownerEmail ? overlay.ownerId : 'u-other', email: me, name: 'Me' })
    if (url === '/api/mcp-changes/7/approve') {
      return respond({ ...detail, state: 'executed', body: init?.body })
    }
    if (url === '/api/mcp-changes/7') return respond(me === overlay.ownerEmail ? detail : overlay)
    return respond({}, 404)
  })
  vi.stubGlobal('fetch', fetchSpy)
  return fetchSpy
}

describe('McpChangeCard', () => {
  it('shows the owner every argument and approves with the set hash', async () => {
    const fetchSpy = stubGateway('riley@example.com')
    renderWithProviders(<McpChangeCard change={overlay} />)

    expect(await screen.findByText(/needs your approval/)).toBeInTheDocument()
    expect(screen.getByText('Retitle the Q3 deck')).toBeInTheDocument()
    const args = await screen.findByTestId('mcp-call-1')
    expect(args.textContent).toContain('"title": "Q3 review — final"')
    expect(screen.getByText('Publishes 1 image on poseidon.example.com for ≤3 min')).toBeInTheDocument()
    expect(screen.getByRole('img', { name: 'Image to publish' })).toHaveAttribute('src', detail.publishes!.images![0])
    expect(screen.getByText(/Uploads 1 file from your dump; nothing is made public/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'r q.pdf' })).toHaveAttribute('href', detail.publishes!.files![0])

    fireEvent.click(screen.getByRole('button', { name: 'Raw' }))
    expect(screen.getByTestId('mcp-call-1').textContent).toBe(ARGS)

    fireEvent.click(screen.getByRole('button', { name: /Approve & apply/ }))
    expect(fetchSpy).not.toHaveBeenCalledWith('/api/mcp-changes/7/approve', expect.anything())
    flushAction()
    await waitFor(() =>
      expect(fetchSpy).toHaveBeenCalledWith(
        '/api/mcp-changes/7/approve',
        expect.objectContaining({ method: 'POST', body: JSON.stringify({ sha256: 'abc123' }) }),
      ),
    )
    expect(await screen.findByText('Applied.')).toBeInTheDocument()
  })

  it('shows someone else neither the calls nor the buttons', async () => {
    const fetchSpy = stubGateway('jordan@example.com')
    renderWithProviders(<McpChangeCard change={overlay} />)

    expect(await screen.findByText(/is waiting on riley@example.com/)).toBeInTheDocument()
    await waitFor(() => expect(fetchSpy).toHaveBeenCalledWith('/api/mcp-changes/7', expect.anything()))
    expect(screen.queryByTestId('mcp-call-1')).toBeNull()
    expect(screen.queryByTestId('mcp-publishes')).toBeNull()
    expect(screen.queryByRole('button', { name: /Approve/ })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Reject' })).toBeNull()
  })

  it('names the teammate who proposed a change to the owner', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) =>
        url === '/api/auth/user' ? respond({ id: 'u-riley', email: 'riley@example.com' }) : respond({ ...detail, proposedBy: 'casey@example.com' }),
      ),
    )
    renderWithProviders(<McpChangeCard change={{ ...overlay, proposedBy: 'casey@example.com' }} />)

    expect(await screen.findByTestId('mcp-proposer')).toHaveTextContent('Proposed by casey@example.com')
    expect(screen.getByText(/Note from their session/)).toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: 'Reject' }))
    expect(screen.getByPlaceholderText(/casey@example.com's session/)).toBeInTheDocument()
  })
})
