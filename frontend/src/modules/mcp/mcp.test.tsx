import { afterEach, describe, expect, it, vi } from 'vitest'
import '@/modules/install'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { Message } from '@/api/types'
import { ActionNote } from '@/components/chat/ActionNote'
import mcp from './index'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

const applied: Message = {
  role: 'system',
  origin: 'action',
  text: '**Google Drive** change set #4 applied, approved by a@example.com\n\n`create_file`',
  action: { kind: 'mcp.applied', ref: '4' },
  seq: 9,
}

describe('mcp module', () => {
  // Same Key, Kind and Order as the Go bucket (gateway/modules/mcp/mcpchanges/inbox.go).
  it('contributes the mcpChanges Inbox bucket and the pendingMcpChanges overlay', () => {
    expect(mcp.inbox?.map(({ kind, key, order }) => ({ kind, key, order }))).toEqual([
      { kind: 'mcp_change', key: 'mcpChanges', order: 30 },
    ])
    expect(mcp.inbox?.[0].itemKey?.({ kind: 'mcp_change', changeId: 7 }, 0)).toBe('mcp:7')
    expect(mcp.sessionOverlays?.pendingMcpChanges?.needsYou?.([{ id: 1 } as never], {} as never)).toBe(true)
    expect(mcp.sessionOverlays?.pendingMcpChanges?.needsYou?.([{ id: 2, proposedBy: 'f@example.com' } as never], {} as never)).toBe(false)
    expect(mcp.inbox?.[0].href?.({ kind: 'mcp_change', changeId: 7 })).toBe('/inbox/mcp-changes/7')
    expect(mcp.routes.map((r) => r.path)).toEqual(['inbox/mcp-changes/:changeId'])
    expect(mcp.settings?.map((b) => `${b.section}/${b.id}`)).toEqual(['mcp-servers/mcp-servers', 'mcp-servers/mcp-proposers'])
  })

  it('expands a decided change set into its calls', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(() => {
      const body = {
        id: 4, vesselName: 'v', ownerEmail: 'a@example.com', serverId: 'gdrive', serverTitle: 'Google Drive', state: 'executed',
        callCount: 1, createdAt: '', expiresAt: '',
        calls: [{ seq: 1, tool: 'create_file', arguments: '{"title":"Plan"}', result: 'created', executed: true }],
      }
      return Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    })
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter>
          <ActionNote message={applied} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(screen.getByTitle('Change set applied')).toBeInTheDocument()
    fireEvent.click(screen.getByText('Show calls'))
    expect(await screen.findByText('created')).toBeInTheDocument()
    expect(screen.getByTestId('mcp-call-1')).toHaveTextContent('"title": "Plan"')
  })
})
