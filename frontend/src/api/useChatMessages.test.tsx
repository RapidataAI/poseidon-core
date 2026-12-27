import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import { testQueryClient } from '@/test/utils'
import { useChatMessages } from './hooks'

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

const hang = (_: string, init?: RequestInit) =>
  new Promise<Response>((_, reject) => init?.signal?.addEventListener('abort', () => reject(init.signal!.reason)))

const page = () =>
  Promise.resolve(new Response(JSON.stringify({ items: [{ seq: 1, role: 'assistant', content: 'hi' }], hasMore: false })))

describe('useChatMessages', () => {
  it('gives up on a response that never arrives and polls again', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    const fetch = vi.fn().mockImplementationOnce(hang).mockImplementation(page)
    vi.stubGlobal('fetch', fetch)
    const client = testQueryClient()
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
    const { result } = renderHook(() => useChatMessages('chat-1'), { wrapper })

    await act(() => vi.advanceTimersByTimeAsync(10_000))
    expect(fetch).toHaveBeenCalledTimes(1)

    await act(() => vi.advanceTimersByTimeAsync(10_000))
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(result.current.data?.items.map((m) => m.seq)).toEqual([1])
  })
})
