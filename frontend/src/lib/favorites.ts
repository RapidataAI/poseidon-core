import { useMemo } from 'react'
import { persistedStore } from '@/lib/storage'
import type { Harness } from '@/lib/providers'
import { harnessEntry, modelSwitchedOff } from '@/lib/agentCatalog'

// A favorite is one launch configuration shortlisted from the model picker.
// Provider is derived from model id (providerForModel) rather than stored.
export interface FavoriteConfig {
  harness: Harness
  model: string
}

export function favoriteKey(f: FavoriteConfig): string {
  return `${f.harness}|${f.model}`
}

const store = persistedStore<FavoriteConfig[]>('modelFavorites', {
  parse: (raw) => {
    if (!raw) return []
    try {
      const arr = JSON.parse(raw)
      if (!Array.isArray(arr)) return []
      return arr.filter(
        (f): f is FavoriteConfig => !!f && typeof f.model === 'string' && typeof f.harness === 'string',
      )
    } catch {
      return []
    }
  },
  serialize: JSON.stringify,
  crossTab: true,
})

export function isFavorite(favorites: FavoriteConfig[], f: FavoriteConfig): boolean {
  return favorites.some((x) => favoriteKey(x) === favoriteKey(f))
}

// Append on add so chip order stays stable while starring.
export function toggleFavorite(f: FavoriteConfig) {
  const cur = store.get()
  store.set(
    isFavorite(cur, f)
      ? cur.filter((x) => favoriteKey(x) !== favoriteKey(f))
      : [...cur, f],
  )
}

// Hides favorites whose agent is unavailable here without dropping them from storage.
export function useFavorites(): FavoriteConfig[] {
  const all = store.use()
  return useMemo(() => all.filter((f) => !!harnessEntry(f.harness) && !modelSwitchedOff(f.model)), [all])
}
