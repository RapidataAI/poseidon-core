import { persistedStore } from '@/lib/storage'

// Which parts of the desktop frame this reader keeps on screen. Both default to
// true; hiding them leaves the routed page alone on the viewport.
export interface ChromeState {
  topBar: boolean
  sidebar: boolean
}

const SHOWN: ChromeState = { topBar: true, sidebar: true }
const HIDDEN: ChromeState = { topBar: false, sidebar: false }

// Per tab: zen in one tab leaves the others framed. A new tab opens with the last choice.
const store = persistedStore<ChromeState>('chrome', {
  storage: 'tabLs',
  parse: (raw) => {
    if (!raw) return SHOWN
    try {
      const v = JSON.parse(raw) as Partial<ChromeState>
      return { topBar: v.topBar !== false, sidebar: v.sidebar !== false }
    } catch {
      return SHOWN
    }
  },
  serialize: JSON.stringify,
  eq: (a, b) => a.topBar === b.topBar && a.sidebar === b.sidebar,
})

export function setChrome(part: keyof ChromeState, shown: boolean) {
  store.set({ ...store.get(), [part]: shown })
}

export function toggleChrome(part: keyof ChromeState) {
  const cur = store.get()
  store.set({ ...cur, [part]: !cur[part] })
}

// One keystroke clears the whole frame and the next one brings all of it back,
// so a reader mid-zen can't be left hunting for which half is still hidden.
export function toggleZen() {
  const cur = store.get()
  store.set(cur.topBar || cur.sidebar ? HIDDEN : SHOWN)
}

export function useChrome(): ChromeState {
  return store.use()
}
