import { persistedStore } from '@/lib/storage'

// How wide the reader keeps the desktop chat rail, dragged from its right edge
// (Sidebar's sash). Per tab, like the frame toggles (lib/chrome); a new tab opens at the last width.
export const SIDEBAR_DEFAULT_WIDTH = 280
export const SIDEBAR_MIN_WIDTH = 200
export const SIDEBAR_MAX_WIDTH = 900
// Drag the sash left of this and the rail collapses instead of shrinking into an
// unreadable strip. The stored width is untouched, so reopening restores it.
export const SIDEBAR_COLLAPSE_WIDTH = 150
// What the stage keeps no matter how far the sash travels — a wide rail is the
// reader's call, an invisible conversation isn't.
const STAGE_MIN_WIDTH = 340

function viewportWidth(): number {
  return typeof window === 'undefined' ? 0 : window.innerWidth
}

// The ceiling the sash can reach right now: the flat cap on a big screen, the
// space left beside the stage on a small one.
export function sidebarMaxWidth(viewport = viewportWidth()): number {
  if (viewport <= 0) return SIDEBAR_MAX_WIDTH
  return Math.max(SIDEBAR_MIN_WIDTH, Math.min(SIDEBAR_MAX_WIDTH, viewport - STAGE_MIN_WIDTH))
}

export function clampSidebarWidth(px: number, viewport = viewportWidth()): number {
  if (!Number.isFinite(px)) return SIDEBAR_DEFAULT_WIDTH
  return Math.min(sidebarMaxWidth(viewport), Math.max(SIDEBAR_MIN_WIDTH, Math.round(px)))
}

// Until the reader drags it, the rail grows with the window so titles fit: 280px up to a
// 1440px window, 460px from about 3100px.
export function sidebarDefaultWidth(viewport = viewportWidth()): number {
  return Math.round(Math.min(460, Math.max(SIDEBAR_DEFAULT_WIDTH, 0.11 * viewport + 120)))
}

const store = persistedStore<number>('sidebarWidth', {
  storage: 'tabLs',
  parse: (raw) => clampSidebarWidth(raw ? parseFloat(raw) : sidebarDefaultWidth()),
  serialize: String,
})

if (typeof window !== 'undefined') {
  // Refit from the stored width on resize so shrinking a window never swallows the stage.
  window.addEventListener('resize', () => store.refresh())
}

export function setSidebarWidth(px: number): void {
  store.set(clampSidebarWidth(px))
}

export function resetSidebarWidth(): void {
  store.remove()
}

export function useSidebarWidth(): number {
  return store.use()
}
