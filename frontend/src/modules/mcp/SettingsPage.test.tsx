import { describe, expect, it } from 'vitest'
import '@/modules/install'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { flushAction } from '@/lib/pendingAction'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { SettingsPage } from '@/pages/SettingsPage'
import { stubFetchRoutes } from '@/test/fetch'

const connections = [
  {
    id: 'linear',
    title: 'Linear',
    pack: 'user/riley',
    auth: 'key',
    requires: [{ name: 'LINEAR_API_KEY', set: false }],
    available: true,
    connected: false,
  },
  { id: 'acme', title: 'Acme', pack: 'user/riley', auth: 'oauth', available: true, connected: true },
  {
    id: 'gdrive',
    title: 'Google Drive',
    pack: 'org/example',
    auth: 'oauth',
    available: true,
    connected: true,
    lapse: { reason: 'refused', at: '2026-12-21T09:30:00Z', detail: 'invalid_grant' },
  },
]

function mount(url: string) {
  const calls = stubFetchRoutes([
    { match: (p) => p === '/api/connections', body: connections },
    { match: (p) => p === '/api/mcp-delegations', body: [] },
    { match: (p) => p === '/api/settings/modules', body: [] },
    { match: (p) => p === '/api/secrets', body: { secrets: [], writable: ['user'] } },
    {
      match: (p) => p === '/api/packs',
      body: { packs: [{ name: 'user/riley', scope: 'user', skills: [], rules: [], required: true, on: true, rev: 0 }], settings: {}, outputStyles: [] },
    },
  ])
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[url]}>
        <Routes>
          <Route path="/settings" element={<SettingsPage />} />
          <Route path="/settings/:section" element={<SettingsPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return calls
}

describe('Settings with the mcp module on', () => {
  // The gateway's connect callback redirects here (mcpgrant settledPath); the slug must keep matching it.
  it('lands an MCP connect on its own tab, apart from Secrets', async () => {
    mount('/settings/mcp-servers?connection=linear&outcome=connected')
    expect(await screen.findByText('Linear connected.')).toBeInTheDocument()
    expect(screen.queryByText('Add secret')).not.toBeInTheDocument()
  })

  it('tells the owner a grant that stopped renewing needs reconnecting', async () => {
    mount('/settings/mcp-servers')
    expect(await screen.findByText('needs reconnecting')).toBeInTheDocument()
    expect(screen.getByText(/Expired or revoked: renewing it failed on .*\(invalid_grant\)/)).toBeInTheDocument()
  })

  it('sends Add key to your own layer with the name filled in', async () => {
    mount('/settings/mcp-servers')
    fireEvent.click(await screen.findByRole('link', { name: 'Add key' }))
    expect(await screen.findByLabelText('Name')).toHaveValue('LINEAR_API_KEY')
    expect(screen.queryByText('Add MCP server')).not.toBeInTheDocument()
  })

  it('removes a server from your own pack after the undo window, then signs it out', async () => {
    const calls = mount('/settings/mcp-servers')
    fireEvent.click((await screen.findAllByRole('button', { name: 'Remove' }))[1])
    expect(screen.getAllByRole('button', { name: 'Remove' })).toHaveLength(1)
    flushAction()
    await waitFor(() =>
      expect(calls.filter((c) => c.method === 'DELETE').map((c) => c.url)).toEqual(['/api/packs/user/riley/files/mcp/acme.yaml', '/api/connections/acme']),
    )
  })
})
