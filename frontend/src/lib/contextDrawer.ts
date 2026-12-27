import { persistedStore } from '@/lib/storage'

// Widths of the chat's stage, the transcript plus the 300px panel. The panel docks only while the
// transcript keeps 480px, and a layout's default-open waits for 680px (1320px window, default rail).
export const drawerDocks = (stage: number) => stage >= 300 + 480
export const drawerOpensItself = (stage: number) => stage >= 300 + 680

// null until the reader first toggles it, so the layout's own default still applies.
const store = persistedStore<boolean | null>('contextDrawer', {
  parse: (raw) => (raw === null ? null : raw === '1' || raw === 'true'),
  serialize: (v) => (v ? '1' : '0'),
  crossTab: true,
})

export function setContextDrawerOpen(open: boolean) {
  store.set(open)
}

export function useContextDrawerOpen(): boolean | null {
  return store.use()
}
