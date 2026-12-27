import { afterEach, expect, it, vi } from 'vitest'
import '@/modules/install'
import { fireEvent, screen } from '@testing-library/react'
import type { Chat, Session } from '@/api/types'
import { renderWithProviders } from '@/test/utils'
import { Logins } from './Logins'

afterEach(() => vi.unstubAllGlobals())

const session = {
  name: 'ves-a',
  logins: [
    { module: 'claude', provider: 'Claude', account: 'Max plan', tokenId: 'tok_a', main: true, usage: [{ label: '5h', used: 0.71 }] },
    { module: 'openrouter', provider: 'OpenRouter', account: 'riley@example.com', main: false },
  ],
} as Session

const noMainSession = {
  name: 'ves-b',
  logins: [{ module: 'openrouter', provider: 'OpenRouter', account: 'riley@example.com', main: false }],
} as Session

it.each([
  {
    name: 'editable with secondary logins',
    sess: session,
    viewOnly: false,
    initialRows: ['ClaudemainMax plan· 5h 71%'],
    expandedRows: ['ClaudemainMax plan· 5h 71%', 'OpenRouterriley@example.com'],
    switches: ['Switch Claude login'],
  },
  {
    name: 'view-only hides switchers but keeps expand toggle',
    sess: session,
    viewOnly: true,
    initialRows: ['ClaudemainMax plan· 5h 71%'],
    expandedRows: ['ClaudemainMax plan· 5h 71%', 'OpenRouterriley@example.com'],
    switches: [],
  },
  {
    name: 'no main login shows all rows without a toggle',
    sess: noMainSession,
    viewOnly: false,
    initialRows: ['OpenRouterriley@example.com'],
    expandedRows: null,
    switches: [],
  },
])('renders logins collapsed to main by default: $name', ({ sess, viewOnly, initialRows, expandedRows, switches }) => {
  vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', { headers: { 'Content-Type': 'application/json' } })))
  const { rerender } = renderWithProviders(<Logins chat={{ id: 'c', viewOnly } as Chat} session={sess} vessel={sess.name} />)
  expect(screen.getAllByRole('listitem').map((li) => li.textContent)).toEqual(initialRows)
  expect(
    screen
      .queryAllByRole('button')
      .map((b) => b.getAttribute('aria-label'))
      .filter(Boolean),
  ).toEqual(switches)
  if (!expandedRows) {
    expect(screen.queryByRole('button', { name: /more/i })).not.toBeInTheDocument()
    return
  }
  const toggle = screen.getByRole('button', { name: '+1 more' })
  expect(toggle).toHaveAttribute('aria-expanded', 'false')
  fireEvent.click(toggle)
  expect(screen.getAllByRole('listitem').map((li) => li.textContent)).toEqual(expandedRows)
  expect(screen.getByRole('button', { name: 'Less' })).toHaveAttribute('aria-expanded', 'true')
  // Switching to another vessel collapses the list again.
  rerender(<Logins chat={{ id: 'c2', viewOnly } as Chat} session={{ ...sess, name: 'ves-other' }} vessel="ves-other" />)
  expect(screen.getAllByRole('listitem').map((li) => li.textContent)).toEqual(initialRows)
})
