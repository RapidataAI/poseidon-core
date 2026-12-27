import { useSyncExternalStore } from 'react'

// ls is a tiny namespaced localStorage helper for UI preferences (provider,
// model, session type, "only mine" filter, …) under `poseidon.*` keys.
// Reads/writes are guarded so SSR/Private-mode can't throw.
// Exported because a cross-tab `storage` listener sees the raw key, not the
// namespaced one `ls` writes.
export const LS_PREFIX = 'poseidon.'
const PREFIX = LS_PREFIX

export const ls = {
  get(key: string): string | null {
    try {
      return localStorage.getItem(PREFIX + key)
    } catch {
      return null
    }
  },
  set(key: string, value: string): void {
    try {
      localStorage.setItem(PREFIX + key, value)
    } catch {
      /* ignore */
    }
  },
  remove(key: string): void {
    try {
      localStorage.removeItem(PREFIX + key)
    } catch {
      /* ignore */
    }
  },
  bool(key: string, fallback = false): boolean {
    const v = ls.get(key)
    return v === null ? fallback : v === '1' || v === 'true'
  },
  setBool(key: string, value: boolean): void {
    ls.set(key, value ? '1' : '0')
  },
}

// tabLs keeps a preference per browser tab: each tab reads its own sessionStorage
// copy, and a new tab starts from the last value any tab wrote to localStorage.
export const tabLs = {
  get(key: string): string | null {
    try {
      const own = sessionStorage.getItem(PREFIX + key)
      if (own !== null) return own
    } catch {
      /* ignore */
    }
    return ls.get(key)
  },
  set(key: string, value: string): void {
    try {
      sessionStorage.setItem(PREFIX + key, value)
    } catch {
      /* ignore */
    }
    ls.set(key, value)
  },
  remove(key: string): void {
    try {
      sessionStorage.removeItem(PREFIX + key)
    } catch {
      /* ignore */
    }
    ls.remove(key)
  },
}

export interface PersistedStoreOptions<T> {
  parse: (raw: string | null) => T
  serialize: (v: T) => string
  storage?: 'ls' | 'tabLs'
  crossTab?: boolean
  eq?: (a: T, b: T) => boolean
  removeWhen?: (v: T) => boolean
  serverSnapshot?: () => T
}

export interface PersistedStore<T> {
  get: () => T
  set: (next: T) => void
  remove: () => void
  subscribe: (listener: () => void) => () => void
  refresh: () => void
  use: () => T
}

// Lazy-initialized reactive store backed by ls or tabLs. Lazy init avoids
// circular-import TDZ when parse() reads module registries and still caches null values.
export function persistedStore<T>(key: string, opts: PersistedStoreOptions<T>): PersistedStore<T> {
  const { parse, serialize, storage = 'ls', crossTab = false, eq = Object.is, removeWhen, serverSnapshot } = opts
  const backend = storage === 'tabLs' ? tabLs : ls
  let initialized = false
  let cached!: T
  const listeners = new Set<() => void>()
  const emit = () => {
    for (const l of listeners) l()
  }
  const get = (): T => {
    if (!initialized) {
      cached = parse(backend.get(key))
      initialized = true
    }
    return cached
  }
  const subscribe = (listener: () => void): (() => void) => {
    listeners.add(listener)
    return () => {
      listeners.delete(listener)
    }
  }

  if (crossTab && typeof window !== 'undefined') {
    window.addEventListener('storage', (e) => {
      if (e.key !== LS_PREFIX + key) return
      const next = parse(e.newValue)
      if (initialized && eq(next, cached)) return
      cached = next
      initialized = true
      emit()
    })
  }

  return {
    get,
    set(next: T) {
      if (eq(next, get())) return
      cached = next
      initialized = true
      if (removeWhen?.(next)) backend.remove(key)
      else backend.set(key, serialize(next))
      emit()
    },
    remove() {
      backend.remove(key)
      cached = parse(null)
      initialized = true
      emit()
    },
    subscribe,
    refresh() {
      const next = parse(backend.get(key))
      if (initialized && eq(next, cached)) return
      cached = next
      initialized = true
      emit()
    },
    use: () => useSyncExternalStore(subscribe, get, serverSnapshot),
  }
}
