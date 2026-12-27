import { useCallback, useSyncExternalStore } from 'react'

// useMediaQuery subscribes to a CSS media query and returns whether it matches,
// re-rendering on change. Built on useSyncExternalStore (same pattern as
// lib/theme) so it stays correct under concurrent rendering and needs no effect.
export function useMediaQuery(query: string): boolean {
  const subscribe = useCallback(
    (cb: () => void) => {
      const mql = window.matchMedia(query)
      mql.addEventListener('change', cb)
      return () => mql.removeEventListener('change', cb)
    },
    [query],
  )
  return useSyncExternalStore(
    subscribe,
    () => window.matchMedia(query).matches,
    () => false, // server/initial: assume desktop so SSR-less first paint matches md+
  )
}

// useIsMobile is the app-wide phone breakpoint: below Tailwind's `md` (768px) the
// dashboard collapses to the single-surface mobile shell (bottom tabs, full-screen
// chat, single-column board). Kept as one helper so the JS breakpoint and the
// `md:` CSS utilities never drift.
export function useIsMobile(): boolean {
  return useMediaQuery('(max-width: 767px)')
}

// SMALL_WINDOW is a phone or a short window, where a chat gives its height to the transcript.
// The `small:` variant in index.css is the same query; change both together.
export const SMALL_WINDOW = '(max-width: 639px), (max-height: 820px)'
