import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import { testQueryClient } from '@/test/utils'
import { useChatStream } from './hooks'

class FakeEventSource {
  static last: FakeEventSource | null = null
  onmessage: ((e: { data: string }) => void) | null = null
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  constructor() {
    FakeEventSource.last = this
  }
  close() {}
  emit(ev: object) {
    this.onmessage?.({ data: JSON.stringify(ev) })
  }
}

beforeEach(() => vi.stubGlobal('EventSource', FakeEventSource))

const client = testQueryClient()
const wrapper = ({ children }: { children: ReactNode }) => (
  <QueryClientProvider client={client}>{children}</QueryClientProvider>
)

// onIdle is what freezes the conversation's turn timer the instant the agent
// reports done, so it must fire on the idle status and on nothing else.
describe('useChatStream', () => {
  it('calls onIdle on an idle status and clears the status line', () => {
    const onIdle = vi.fn()
    const { result } = renderHook(() => useChatStream('chat-1', true, onIdle), { wrapper })
    const es = FakeEventSource.last!

    act(() => es.emit({ type: 'status', phase: 'tool', label: 'Bash' }))
    expect(result.current.status).toEqual({ phase: 'tool', label: 'Bash' })
    expect(onIdle).not.toHaveBeenCalled()

    act(() => es.emit({ type: 'status', phase: 'idle' }))
    expect(result.current.status).toBeNull()
    expect(onIdle).toHaveBeenCalledTimes(1)
  })

  it('calls the latest onIdle without reconnecting', () => {
    const first = vi.fn()
    const second = vi.fn()
    const { rerender } = renderHook(({ cb }) => useChatStream('chat-1', true, cb), {
      wrapper,
      initialProps: { cb: first },
    })
    const es = FakeEventSource.last!

    rerender({ cb: second })
    expect(FakeEventSource.last).toBe(es)

    act(() => es.emit({ type: 'status', phase: 'idle' }))
    expect(first).not.toHaveBeenCalled()
    expect(second).toHaveBeenCalledTimes(1)
  })

  // The idle frame can land while the EventSource is reconnecting; the server
  // replays only a live sticky, so a stale line must not survive the reopen.
  it('drops a status the reconnect does not replay, keeps one it does', () => {
    const { result } = renderHook(() => useChatStream('chat-1', true), { wrapper })
    const es = FakeEventSource.last!

    act(() => es.emit({ type: 'status', phase: 'thinking', label: 'Thinking…' }))
    act(() => es.onerror?.())
    expect(result.current.status).toEqual({ phase: 'thinking', label: 'Thinking…' })

    act(() => es.onopen?.())
    expect(result.current.status).toBeNull()

    act(() => es.emit({ type: 'status', phase: 'tool', label: 'Reading files' }))
    expect(result.current.status).toEqual({ phase: 'tool', label: 'Reading files' })
  })
})
