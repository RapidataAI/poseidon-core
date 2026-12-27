import type { QueryClient, QueryKey } from '@tanstack/react-query'

export interface Patch {
  key: QueryKey
  fn: (cur: never) => unknown
}

// patch rewrites every cached query under key (a prefix, like invalidateQueries); a query not loaded yet stays unloaded.
export function patch<T>(key: QueryKey, fn: (cur: T) => T): Patch {
  return { key, fn: fn as (cur: never) => unknown }
}

// optimistic draws a write's result into the cache now and returns what puts it back: return it from
// onMutate and call it in onError. Cancelling first keeps an in-flight poll from overwriting the patch.
export async function optimistic(qc: QueryClient, patches: Patch[]): Promise<() => void> {
  await Promise.all(patches.map((p) => qc.cancelQueries({ queryKey: p.key })))
  const prev: [QueryKey, unknown][] = []
  for (const p of patches) {
    for (const [key, data] of qc.getQueriesData({ queryKey: p.key })) {
      if (data === undefined) continue
      prev.push([key, data])
      qc.setQueryData(key, p.fn(data as never))
    }
  }
  return () => {
    for (const [key, data] of prev.reverse()) qc.setQueryData(key, data)
  }
}
