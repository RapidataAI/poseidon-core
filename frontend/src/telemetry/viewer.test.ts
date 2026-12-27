import { trace } from '@opentelemetry/api'
import { AlwaysOnSampler, InMemorySpanExporter, SimpleSpanProcessor, TracerProvider } from '@opentelemetry/sdk-trace'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import type { User } from '@/api/types'
import { viewerSpanAttributes } from '@/modules/slots'
import { setViewerSpanAttributes, ViewerSpanProcessor } from './viewer'

const exporter = new InMemorySpanExporter()
const ada: User = { id: 'u1', sub: 's1', email: 'ada@example.com', name: 'Ada' }

describe('ViewerSpanProcessor', () => {
  beforeAll(() => {
    trace.setGlobalTracerProvider(
      new TracerProvider({ sampler: new AlwaysOnSampler(), spanProcessors: [new ViewerSpanProcessor(), new SimpleSpanProcessor({ exporter })] }),
    )
  })
  afterAll(() => trace.disable())

  it('stamps spans started after the viewer is known, and none before', () => {
    trace.getTracer('t').startSpan('before').end()
    setViewerSpanAttributes(viewerSpanAttributes(ada, [
      { id: 'a', spanAttributes: (u) => ({ who: u.email, client: 'A' }) },
      { id: 'b', spanAttributes: () => ({ client: 'B' }) },
      { id: 'broken', spanAttributes: () => { throw new Error('boom') } },
    ]))
    trace.getTracer('t').startSpan('after').end()
    const [before, after] = exporter.getFinishedSpans()
    expect(before.attributes).toEqual({})
    expect(after.attributes).toEqual({ who: 'ada@example.com', client: 'B' })
  })
})
