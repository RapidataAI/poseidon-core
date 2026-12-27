import { useEffect, useLayoutEffect, useRef } from 'react'
import { useLocation } from 'react-router-dom'
import { SpanStatusCode, trace } from '@opentelemetry/api'

// Scope name, not service name: a shared collector may route other scope names into
// business tables, so Poseidon's scopes are module paths — the rule pkg/obs enforces for Go.
const SCOPE = 'github.com/RapidataAI/poseidon-core/frontend'

// routePattern reduces a pathname to the shape of the route rather than the
// route itself: "/chat/session-abc" becomes "/chat/:id". Every dashboard route
// is a tab plus at most an id, so this keeps the attribute's cardinality at the
// number of tabs and keeps session and chat ids out of the span.
export function routePattern(pathname: string): string {
  const segments = pathname.split('/').filter(Boolean)
  if (segments.length === 0) return '/'
  return '/' + segments[0] + segments.slice(1).map(() => '/:id').join('')
}

export type NavVia = 'rail' | 'segment' | 'menu'

let pendingVia: { via: NavVia; at: number } | null = null

// markNavVia tags the navigation a top-bar click is about to cause with the control
// that caused it. A mark the router never consumes (a click on the current page) expires.
export function markNavVia(via: NavVia) {
  pendingVia = { via, at: performance.now() }
}

function peekNavVia(): NavVia | undefined {
  return pendingVia && performance.now() - pendingVia.at < 1000 ? pendingVia.via : undefined
}

function takeNavVia(): NavVia | undefined {
  const mark = pendingVia
  pendingVia = null
  return mark && performance.now() - mark.at < 1000 ? mark.via : undefined
}

// useRouteChangeSpans records one span per client-side navigation, from the
// location change to the first paint that follows it. That is the number that
// says whether a sluggish tab switch is the dashboard's own rendering or the
// gateway call underneath it — the initial load is the document-load span's job,
// so the first location is skipped.
//
// The tracer comes from the global API, which is a no-op until (and unless)
// setupTelemetry registers a provider. Nothing here has to know whether
// telemetry is on.
export function useRouteChangeSpans() {
  const { pathname } = useLocation()
  const previous = useRef<string | null>(null)
  const previousPath = useRef<string | null>(null)

  // A layout effect, so the load is pending before any page's passive useRouteReady runs.
  useLayoutEffect(() => {
    const from = previousPath.current
    previousPath.current = pathname
    if (from === null) beginLoad(pathname, 0, 'cold')
    else if (from !== pathname) beginLoad(pathname, takeIntent() ?? performance.now(), 'warm', peekNavVia())
  }, [pathname])

  useEffect(() => {
    const to = routePattern(pathname)
    const from = previous.current
    previous.current = to
    if (from === null || from === to) return

    const via = takeNavVia()
    const span = trace.getTracer(SCOPE).startSpan('route.change', {
      attributes: {
        'poseidon.route.from': from,
        'poseidon.route.to': to,
        ...(via && { 'poseidon.route.via': via }),
      },
    })
    let ended = false
    const end = () => {
      if (ended) return
      ended = true
      span.end()
    }
    // Two frames: the first callback runs before the browser paints the
    // committed render, the second after it.
    let inner = 0
    const outer = requestAnimationFrame(() => {
      inner = requestAnimationFrame(end)
    })
    return () => {
      cancelAnimationFrame(outer)
      cancelAnimationFrame(inner)
      // A navigation landing before the paint supersedes this one; end the span
      // anyway so it is exported rather than dropped unfinished.
      end()
    }
  }, [pathname])
}

// A pending load of one pathname: from navigation intent (or navigationStart on a cold open) until its page
// says its content is on screen. Hidden time marks it so percentiles can drop it.
type PendingLoad = { path: string; start: number; kind: 'cold' | 'warm'; via?: NavVia; hidden: boolean }

let pendingLoad: PendingLoad | null = null
let pendingIntent: number | null = null

function onVisibility() {
  if (pendingLoad && document.visibilityState === 'hidden') pendingLoad.hidden = true
}

function onIntent(e: MouseEvent) {
  if (e.button === 0 && e.target instanceof Element && e.target.closest('a[href]')) pendingIntent = performance.now()
}

if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', onVisibility)
  document.addEventListener('click', onIntent, true)
}

function takeIntent(): number | undefined {
  const at = pendingIntent
  pendingIntent = null
  return at !== null && performance.now() - at < 1000 ? at : undefined
}

function beginLoad(path: string, start: number, kind: PendingLoad['kind'], via?: NavVia) {
  pendingLoad = { path, start, kind, via, hidden: document.visibilityState === 'hidden' }
}

export type RouteFailure = 'denied' | 'failed'

// useRouteReady ends the route.ready span of route (a routePattern) once ready turns true
// and the content has painted; a failure ends it at once with that outcome. The first page to
// report for a load wins.
export function useRouteReady(route: string, ready: boolean, failure?: RouteFailure) {
  const { pathname } = useLocation()
  useEffect(() => {
    const load = pendingLoad
    if (!load || load.path !== pathname || routePattern(pathname) !== route || (!ready && !failure)) return
    pendingLoad = null
    const end = () => {
      const span = trace.getTracer(SCOPE).startSpan('route.ready', {
        startTime: performance.timeOrigin + load.start,
        attributes: {
          'poseidon.route.to': route,
          'poseidon.route.kind': load.kind,
          'poseidon.route.outcome': failure ?? 'ready',
          'poseidon.route.hidden': load.hidden || document.visibilityState === 'hidden',
          ...(load.via && { 'poseidon.route.via': load.via }),
        },
      })
      if (failure === 'failed') span.setStatus({ code: SpanStatusCode.ERROR })
      span.end()
    }
    // Two frames, as in route.change: the second runs after the committed render has painted.
    if (failure) end()
    else requestAnimationFrame(() => requestAnimationFrame(end))
  }, [route, ready, failure, pathname])
}
