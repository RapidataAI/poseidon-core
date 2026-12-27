import { describe, expect, it } from 'vitest'
import { fireEvent, screen } from '@testing-library/react'
import { stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { RequestAccess } from './RequestAccess'

function serve(status: number, body: unknown) {
  return stubFetchRoutes([{ match: () => true, body, status }])
}

describe('RequestAccess', () => {
  it('asks the owner once and says who will see it', async () => {
    const calls = serve(200, { status: 'requested', owner: { email: 'ann@example.com', name: 'Ann' } })
    renderWithProviders(<RequestAccess chatId="session-x" />)
    fireEvent.click(screen.getByRole('button', { name: 'Request access' }))
    expect(await screen.findByText('Request sent. Ann can share it from their Inbox.')).toBeInTheDocument()
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual(['POST /api/chats/session-x/access-request'])
    expect(screen.queryByRole('button', { name: 'Request access' })).not.toBeInTheDocument()
  })

  it('keeps the button for a retry when the request fails', async () => {
    serve(500, { error: 'internal' })
    renderWithProviders(<RequestAccess chatId="session-x" />)
    fireEvent.click(screen.getByRole('button', { name: 'Request access' }))
    expect(await screen.findByText("Couldn't send the request. Try again.")).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Request access' })).toBeEnabled()
  })
})
