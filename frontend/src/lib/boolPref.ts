import { persistedStore } from '@/lib/storage'

// Per-device boolean preference with cross-tab sync.
export function boolPref(key: string, fallback: boolean) {
  const store = persistedStore<boolean>(key, {
    parse: (raw) => (raw === null ? fallback : raw === '1' || raw === 'true'),
    serialize: (v) => (v ? '1' : '0'),
    crossTab: true,
  })
  return { get: store.get, set: store.set, use: store.use }
}
