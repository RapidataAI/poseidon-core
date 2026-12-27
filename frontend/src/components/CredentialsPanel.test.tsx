import { afterEach, expect, it, vi } from 'vitest'
import { screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { CredentialsPanel } from '@/components/CredentialsPanel'
import type { CredentialSlotEntry } from '@/modules/types'
import { renderWithProviders } from '@/test/utils'

afterEach(() => {
  vi.unstubAllGlobals()
})

it('renders module agent and account slots ordered by order, with callback tab selection and attention', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const body = String(input).endsWith('/api/user/credentials') ? { hasOpenRouter: false } : {}
      return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }),
  )
  const slots: CredentialSlotEntry[] = [
    { id: 'late-agent', order: 20, kind: 'agent', Slot: () => <div data-testid="card">Late agent</div> },
    { id: 'early-agent', order: 10, kind: 'agent', Slot: () => <div data-testid="card">Early agent</div> },
    {
      id: 'vcs-account',
      order: 100,
      kind: 'account',
      callbackParam: 'vcs',
      useAttention: () => true,
      Slot: ({ highlight }) => <div data-testid="vcs-card" data-highlight={String(highlight)}>VCS slot</div>,
    },
    {
      id: 'named-account',
      order: 200,
      kind: 'account',
      tabLabel: 'Named service',
      Slot: () => <div>Named account</div>,
    },
  ]
  const { unmount } = renderWithProviders(
    <MemoryRouter initialEntries={['/settings/api-keys?vcs=connected']}>
      <CredentialsPanel highlight="vcs-account" slots={slots} />
    </MemoryRouter>,
  )
  expect(await screen.findByRole('tab', { name: /^Other services/ })).toHaveAttribute('aria-selected', 'true')
  expect(screen.getByRole('tab', { name: /Other services\s*\(needs attention\)/ })).toBeInTheDocument()
  expect(screen.getByRole('tab', { name: 'Named service' })).toBeInTheDocument()
  expect(screen.getByTestId('vcs-card')).toHaveAttribute('data-highlight', 'true')
  expect(screen.getAllByTestId('card').map((el) => el.textContent)).toEqual(['Early agent', 'Late agent'])

  unmount()

  renderWithProviders(
    <MemoryRouter initialEntries={['/settings/api-keys?tab=other']}>
      <CredentialsPanel slots={slots.filter((s) => s.id !== 'vcs-account')} />
    </MemoryRouter>,
  )
  expect(await screen.findByRole('tab', { name: 'Agents' })).toHaveAttribute('aria-selected', 'true')
  expect(screen.queryByRole('tab', { name: /^Other services/ })).not.toBeInTheDocument()
})
