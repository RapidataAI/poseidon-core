import { vi } from 'vitest'

export type Captured = { url: string; method: string; body: unknown }

export type FetchRoute = {
  match: string | RegExp | ((url: string, init?: RequestInit) => boolean)
  body?: unknown
  respond?: (url: string, init?: RequestInit) => unknown | Response | Promise<unknown | Response>
  status?: number
}

// Stubs global fetch against a route map or ordered matchers and records every call.
export function stubFetchRoutes(routes: Record<string, unknown> | FetchRoute[], fallback: unknown = {}): Captured[] {
  const calls: Captured[] = []
  const list: FetchRoute[] = Array.isArray(routes)
    ? routes
    : Object.entries(routes).map(([prefix, body]) => ({ match: prefix, body }))
  const spy = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    let body: unknown = init?.body
    if (typeof init?.body === 'string') {
      try {
        body = JSON.parse(init.body)
      } catch {
        body = init.body
      }
    }
    calls.push({ url, method: init?.method ?? 'GET', body })
    for (const r of list) {
      const hit =
        typeof r.match === 'string'
          ? url.startsWith(r.match)
          : r.match instanceof RegExp
            ? r.match.test(url)
            : r.match(url, init)
      if (!hit) continue
      const out = r.respond ? await r.respond(url, init) : await r.body
      if (out instanceof Response) return r.respond ? out : out.clone()
      return new Response(JSON.stringify(out), {
        status: r.status ?? 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    if (fallback instanceof Response) return fallback.clone()
    return new Response(JSON.stringify(fallback), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  })
  vi.stubGlobal('fetch', spy)
  return calls
}

// Stubs global fetch and records every call, so a test can assert what a
// mutation actually sent rather than that a mocked hook was invoked.
export function stubFetch(json: unknown = {}) {
  return stubFetchRoutes([], json)
}
