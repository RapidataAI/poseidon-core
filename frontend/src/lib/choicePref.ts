import { persistedStore } from '@/lib/storage'

// Per-device preference constrained to a fixed set of ids with cross-tab sync.
export function choicePref(key: string, fallback: string, choices: readonly string[]) {
  const parse = (raw: string | null) => (raw !== null && choices.includes(raw) ? raw : fallback)
  const store = persistedStore<string>(key, {
    parse,
    serialize: (v) => v,
    crossTab: true,
  })
  return {
    get: store.get,
    set: (next: string) => store.set(parse(next)),
    use: store.use,
  }
}
