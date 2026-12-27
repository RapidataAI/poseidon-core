// Browser tracing for the dashboard. Two things come out of it: document-load
// and route-change spans, which say whether the dashboard itself is slow, and
// fetch spans carrying W3C traceparent to the gateway, which extend the
// gateway's existing trace one hop to the left — a slow board resolves to a
// gateway route and the query behind it instead of an argument.
import { context, propagation, trace } from '@opentelemetry/api'
import {
  CompositePropagator,
  setGlobalErrorHandler,
  W3CBaggagePropagator,
  W3CTraceContextPropagator,
} from '@opentelemetry/core'
import { OTLPTraceExporter } from '@opentelemetry/exporter-trace-otlp-proto'
import { registerInstrumentations } from '@opentelemetry/instrumentation'
import { DocumentLoadInstrumentation } from '@opentelemetry/instrumentation-document-load'
import { FetchInstrumentation } from '@opentelemetry/instrumentation-fetch'
import { defaultResource, resourceFromAttributes } from '@opentelemetry/resources'
import {
  AlwaysOnSampler,
  BatchSpanProcessor,
  StackContextManager,
  TracerProvider,
} from '@opentelemetry/sdk-trace'
import { ATTR_SERVICE_NAME } from '@opentelemetry/semantic-conventions'
import { parseResourceAttributes, readRuntimeConfig } from '@/lib/runtimeConfig'
import { ViewerSpanProcessor } from './viewer'

// The dashboard's service.name; trace backends filter and index on it, so keep it stable.
const SERVICE_NAME = 'poseidon-frontend'

let started = false

export function setupTelemetry() {
  if (started) return
  const { otlpEndpoint, resourceAttributes } = readRuntimeConfig()
  // No endpoint: local dev, or the deploy-time kill switch. Registering nothing
  // leaves the app on the untouched global no-op tracer.
  if (!otlpEndpoint) return
  started = true

  // Telemetry must never surface as an app failure. The SDK routes export
  // errors — a collector outage, a blocked request, a CORS refusal — through
  // this handler, which would otherwise console.error them at the user; debug
  // keeps them readable to whoever is looking and invisible to everyone else.
  setGlobalErrorHandler((error) => {
    console.debug('telemetry', error)
  })

  const provider = new TracerProvider({
    resource: resourceFromAttributes({
      ...defaultResource().attributes,
      // service.namespace / deployment.environment / service.version arrive from
      // the same Helm value the Go binaries read, so both sides label spans
      // identically. service.name is set after them because it is this app's
      // identity, not the deployment's, and must win.
      ...parseResourceAttributes(resourceAttributes),
      [ATTR_SERVICE_NAME]: SERVICE_NAME,
    }),
    spanProcessors: [
      new ViewerSpanProcessor(),
      new BatchSpanProcessor({ exporter: new OTLPTraceExporter({ url: otlpEndpoint }) }),
    ],
    // 100%: a browser emits few spans next to the gateway, and a sampled
    // trace would be a trace missing its left end.
    sampler: new AlwaysOnSampler(),
  })
  trace.setGlobalTracerProvider(provider)
  context.setGlobalContextManager(new StackContextManager().enable())
  propagation.setGlobalPropagator(
    new CompositePropagator({
      propagators: [new W3CTraceContextPropagator(), new W3CBaggagePropagator()],
    }),
  )

  registerInstrumentations({
    instrumentations: [
      new DocumentLoadInstrumentation(),
      new FetchInstrumentation({
        // traceparent goes to the gateway and nowhere else. The gateway serves
        // this bundle, so every API call is same-origin — which the SDK already
        // treats as propagate-by-default — and this stays empty so no
        // third-party origin ever receives a header it did not ask for.
        propagateTraceHeaderCorsUrls: [],
        // The exporter's own POST is not a span. (It also unwraps fetch to call
        // through, so this is the second of two guards against the export →
        // span → export loop.)
        ignoreUrls: [otlpEndpoint],
        clearTimingResources: true,
      }),
    ],
  })
}
