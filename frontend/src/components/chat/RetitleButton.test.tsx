import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { renderWithProviders } from '@/test/utils'
import { RETITLE_WAIT_MS, RetitleButton } from './RetitleButton'

function respond(status: number, body?: unknown) {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

describe('RetitleButton', () => {
  it('queues a retitle and spins until the shown title changes', async () => {
    const fetchSpy = vi.fn(async () => respond(202))
    vi.stubGlobal('fetch', fetchSpy)
    const { rerender } = renderWithProviders(<RetitleButton chatId="c-1" title="Fix the budget cap" />)
    const button = screen.getByRole('button', { name: 'Refresh title' })

    fireEvent.click(button)
    await waitFor(() =>
      expect(fetchSpy).toHaveBeenCalledWith('/api/chats/c-1/retitle', expect.objectContaining({ method: 'POST' })),
    )
    // The request only queues the pass, so the wait outlives it.
    await act(async () => {})
    expect(button).toHaveAttribute('aria-busy', 'true')

    rerender(<RetitleButton chatId="c-1" title="Stripe invoice sync EU VAT fix" />)
    expect(button).toHaveAttribute('aria-busy', 'false')
  })

  it('stops and shows the reason when the gateway refuses', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => respond(409, { error: 'no_session', message: 'This chat has no live session to retitle.' })),
    )
    renderWithProviders(<RetitleButton chatId="c-1" title="Old title" />)
    const button = screen.getByRole('button', { name: 'Refresh title' })

    fireEvent.click(button)
    await waitFor(() => expect(button).toHaveAttribute('title', 'This chat has no live session to retitle.'))
    expect(button).toHaveAttribute('aria-busy', 'false')
  })

  it('gives up waiting when no new title arrives', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const fetchSpy = vi.fn(async () => respond(202))
    vi.stubGlobal('fetch', fetchSpy)
    renderWithProviders(<RetitleButton chatId="c-1" title="Same title" />)
    const button = screen.getByRole('button', { name: 'Refresh title' })

    fireEvent.click(button)
    await waitFor(() => expect(fetchSpy).toHaveBeenCalled())
    await act(async () => {})
    expect(button).toHaveAttribute('aria-busy', 'true')

    await act(async () => {
      vi.advanceTimersByTime(RETITLE_WAIT_MS)
    })
    expect(button).toHaveAttribute('aria-busy', 'false')
  })
})
