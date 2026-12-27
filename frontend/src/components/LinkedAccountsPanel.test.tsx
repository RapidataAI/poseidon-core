import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, screen } from '@testing-library/react'
import { LinkedAccountsPanel } from '@/components/LinkedAccountsPanel'
import { renderWithProviders } from '@/test/utils'

afterEach(() => {
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const accounts = [
  { kind: 'oidc', issuer: 'https://idp', externalId: 's1', label: 'ada@example.com', signIn: true },
  { kind: 'github', issuer: 'github.com', externalId: '42', label: 'ada-gh' },
]

it.each([
  { name: 'lists accounts; only a non-sign-in one unlinks', draw: false, codeReply: null, wantText: 'ada-gh' },
  { name: 'a drawn code says what to send', draw: true, codeReply: json({ code: 'K7QX2MPA', expiresAt: '2030-01-01T10:10:00Z' }), wantText: 'link K7QX2MPA' },
  { name: 'a failed draw says so', draw: true, codeReply: json({ error: 'internal', message: 'no' }, 500), wantText: 'Could not make a link code' },
])('$name', async ({ draw, codeReply, wantText }) => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => (String(input).startsWith('/api/user/accounts/codes') ? (codeReply ?? json({}, 404)) : json({ accounts }))),
  )
  renderWithProviders(<LinkedAccountsPanel />)
  expect(await screen.findByText('ada-gh')).toBeInTheDocument()
  expect(screen.getAllByRole('button', { name: /Unlink/ })).toHaveLength(1)
  if (draw) fireEvent.click(screen.getByRole('button', { name: /Get a link code/ }))
  expect(await screen.findByText(new RegExp(wantText))).toBeInTheDocument()
})
