import { useEffect } from 'react'
import { act, render } from '@testing-library/react'
import { MemoryRouter, useNavigate } from 'react-router-dom'
import { trace } from '@opentelemetry/api'
import { AlwaysOnSampler, InMemorySpanExporter, SimpleSpanProcessor, TracerProvider } from '@opentelemetry/sdk-trace'
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { useRouteChangeSpans, useRouteReady, type RouteFailure } from './routeSpans'

const exporter = new InMemorySpanExporter()
const nav: { go: (path: string) => void } = { go: () => {} }

function Page({ ready, failure }: { ready: boolean; failure?: RouteFailure }) {
  useRouteChangeSpans()
  useRouteReady('/chat/:id', ready, failure)
  const navigate = useNavigate()
  useEffect(() => {
    nav.go = navigate
  }, [navigate])
  return null
}

function readySpans() {
  return exporter.getFinishedSpans().filter((s) => s.name === 'route.ready')
}

describe('useRouteReady', () => {
  beforeAll(() => {
    trace.setGlobalTracerProvider(new TracerProvider({ sampler: new AlwaysOnSampler(), spanProcessors: [new SimpleSpanProcessor({ exporter })] }))
  })
  afterAll(() => trace.disable())
  beforeEach(() => exporter.reset())

  it.each([
    { name: 'cold open, ready after data', warm: false, hide: false, failure: undefined, want: { kind: 'cold', outcome: 'ready', hidden: false } },
    { name: 'chat to chat, ready at once', warm: true, hide: false, failure: undefined, want: { kind: 'warm', outcome: 'ready', hidden: false } },
    { name: 'denied chat', warm: false, hide: false, failure: 'denied' as const, want: { kind: 'cold', outcome: 'denied', hidden: false } },
    { name: 'tab hidden mid-load', warm: false, hide: true, failure: undefined, want: { kind: 'cold', outcome: 'ready', hidden: true } },
  ])('$name', async ({ warm, hide, failure, want }) => {
    const view = render(
      <MemoryRouter initialEntries={['/chat/a']}>
        <Page ready={warm} failure={failure} />
      </MemoryRouter>,
    )
    if (warm) {
      await vi.waitFor(() => expect(readySpans()).toHaveLength(1))
      exporter.reset()
      act(() => nav.go('/chat/b'))
    }
    if (hide) {
      vi.spyOn(document, 'visibilityState', 'get').mockReturnValueOnce('hidden')
      document.dispatchEvent(new Event('visibilitychange'))
    }
    view.rerender(
      <MemoryRouter initialEntries={['/chat/a']}>
        <Page ready failure={failure} />
      </MemoryRouter>,
    )
    await vi.waitFor(() => expect(readySpans()).toHaveLength(1))
    expect(readySpans()[0].attributes).toMatchObject({
      'poseidon.route.to': '/chat/:id',
      'poseidon.route.kind': want.kind,
      'poseidon.route.outcome': want.outcome,
      'poseidon.route.hidden': want.hidden,
    })
    view.unmount()
  })
})
