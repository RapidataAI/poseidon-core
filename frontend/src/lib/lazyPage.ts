import { createElement, lazy, type ComponentType, type LazyExoticComponent } from 'react'
import { matchPath } from 'react-router-dom'

// A page split out of the initial bundle: it loads on first render, or earlier on preload.
export type LazyPage<P extends object> = ComponentType<P> & { preload: () => Promise<unknown> }

// lazyPage loads a page's code when it is first needed; a failed load clears both the cached
// promise and the React.lazy wrapper so a Retry actually re-runs the dynamic import.
export function lazyPage<P extends object>(load: () => Promise<ComponentType<P>>): LazyPage<P> {
  let pending: Promise<{ default: ComponentType<P> }> | undefined
  let inner: LazyExoticComponent<ComponentType<P>> | undefined
  const get = () =>
    (pending ??= load().then(
      (c) => ({ default: c }),
      (err) => {
        pending = undefined
        inner = undefined
        throw err
      },
    ))
  const render = () => {
    renderLoads++
    return get().finally(() => renderLoads--)
  }
  const ensureInner = () => (inner ??= lazy(render))
  const Page = ((props: P) => createElement(ensureInner(), props)) as LazyPage<P>
  Page.preload = get
  return Page
}

let renderLoads = 0

const CHUNK_RELOAD_KEY = 'poseidon-chunk-reload'

// isChunkLoadError matches dynamic-import / Vite preload failures after a deploy.
export function isChunkLoadError(err: unknown): boolean {
  const msg = err instanceof Error ? `${err.name}: ${err.message}` : String(err ?? '')
  return /Failed to fetch dynamically imported module|Importing a module script failed|ChunkLoadError|Unable to preload CSS|error loading dynamically imported module/i.test(
    msg,
  )
}

// reloadOncePerMinute reloads into a newer build at most once a minute so a broken build cannot loop.
export function reloadOncePerMinute(): boolean {
  try {
    const last = Number(sessionStorage.getItem(CHUNK_RELOAD_KEY) ?? 0)
    if (Date.now() - last < 60_000) return false
    sessionStorage.setItem(CHUNK_RELOAD_KEY, String(Date.now()))
  } catch {
    return false
  }
  window.location.reload()
  return true
}

const prefetches: { path: string; preload: () => Promise<unknown> }[] = []
let activePrefetches = 0

// installStaleChunkReload reloads into the new build when a deploy removed code a page needs;
// a hover prefetch's miss waits for the click, since nothing on screen needs the chunk yet.
export function installStaleChunkReload() {
  window.addEventListener('vite:preloadError', (e) => {
    if (activePrefetches > 0 && renderLoads === 0) return
    if (reloadOncePerMinute()) e.preventDefault()
  })
}

// registerRoutePrefetch lets a link to path (a route pattern) start loading its page on intent.
export function registerRoutePrefetch(path: string, element: unknown) {
  const preload = (element as { type?: { preload?: () => Promise<unknown> } } | null)?.type?.preload
  if (preload) prefetches.push({ path: path.startsWith('/') ? path : `/${path}`, preload })
}

// prefetchRoute starts loading the page pathname routes to, if it is a lazy one.
export function prefetchRoute(pathname: string) {
  for (const p of prefetches) {
    if (matchPath(p.path, pathname)) {
      activePrefetches++
      void p.preload()
        .catch(() => {})
        .finally(() => {
          activePrefetches = Math.max(0, activePrefetches - 1)
        })
      return
    }
  }
}

// installRoutePrefetch prefetches a same-origin link's page when the pointer or focus reaches it.
export function installRoutePrefetch() {
  const onIntent = (e: Event) => {
    const a = e.target instanceof Element ? e.target.closest('a[href]') : null
    if (!(a instanceof HTMLAnchorElement) || a.origin !== window.location.origin) return
    prefetchRoute(a.pathname)
  }
  document.addEventListener('pointerover', onIntent, { passive: true })
  document.addEventListener('focusin', onIntent)
  document.addEventListener('touchstart', onIntent, { passive: true })
}
