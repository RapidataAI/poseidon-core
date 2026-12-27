import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { AgentProfilesPanel } from './AgentProfilesPanel'

const data = {
  profiles: [
    {
      name: 'tickets-triage', module: 'tickets', moduleTitle: 'Tickets', pack: 'org/example', rev: 2, web: false,
      allow: { mcp: ['linear'], secrets: [] },
      spec: { skills: ['tickets'], mcp: [], secrets: [], model: 'pane-small', effort: 'low', deny: [] },
      agents: '# Ticket triage\n', canEdit: true,
      available: [{ name: 'tickets', pack: 'platform', description: 'Tickets.' }, { name: 'ticket-triage', pack: 'org/example', description: 'Rubric.' }],
    },
  ],
  models: ['opus', 'sonnet', 'haiku'],
  tools: ['Bash', 'WebFetch'],
  catalog: { mcp: ['linear', 'sentry'], secrets: ['METRICS_API_KEY'] },
}

afterEach(() => vi.restoreAllMocks())

// Edits made across tabs save together; only allowed grants switch.
it('edits a profile inside what its module allows', async () => {
  const puts: unknown[] = []
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    if (init?.method === 'PUT') puts.push(JSON.parse(String(init.body)))
    const body = String(input) === '/api/agent-profiles' ? data : { rev: 3 }
    return Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }))
  })
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <AgentProfilesPanel name="tickets-triage" />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  fireEvent.click(await screen.findByRole('tab', { name: /Skills/ }))
  fireEvent.click(screen.getByRole('switch', { name: 'ticket-triage' }))
  fireEvent.click(screen.getByRole('tab', { name: /Access/ }))
  expect(screen.queryByRole('switch', { name: 'sentry' })).toBeNull()
  expect(screen.getAllByText(/doesn't allow it/)).toHaveLength(2)
  fireEvent.click(screen.getByRole('switch', { name: 'linear' }))
  fireEvent.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(puts).toHaveLength(1))
  expect(puts[0]).toMatchObject({ baseRev: 2, spec: { skills: ['ticket-triage', 'tickets'], mcp: ['linear'], model: 'pane-small' } })
})
