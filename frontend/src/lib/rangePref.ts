import { persistedStore } from '@/lib/storage'

// Per-device whole number clamped to [min, max] with cross-tab sync.
export function rangePref(key: string, fallback: number, min: number, max: number) {
  const parse = (raw: string | null) => {
    const v = parseFloat(raw ?? '')
    return Number.isFinite(v) ? Math.min(max, Math.max(min, Math.round(v))) : fallback
  }
  const store = persistedStore<number>(key, {
    parse,
    serialize: String,
    crossTab: true,
  })
  return {
    fallback,
    min,
    max,
    get: store.get,
    set: (next: number) => store.set(parse(String(next))),
    use: store.use,
  }
}

export type RangePref = ReturnType<typeof rangePref>
