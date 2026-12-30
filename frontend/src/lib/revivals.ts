import { SPAWN_GRACE_MS } from '@/lib/chat'
import { persistedStore } from '@/lib/storage'

// A revival is a vessel a person asked back (or a fork of one), kept per browser so its chat still shows it
// starting after a reload. It ends once the vessel is ready, or here when nothing ever came up.
const REVIVAL_TTL_MS = 15 * 60_000

type Revivals = Record<string, number>

function parse(raw: string | null): Revivals {
  try {
    const all = JSON.parse(raw ?? '{}') as Revivals
    return Object.fromEntries(Object.entries(all).filter(([, at]) => Date.now() - at < REVIVAL_TTL_MS))
  } catch {
    return {}
  }
}

const store = persistedStore<Revivals>('revivals', {
  parse,
  serialize: JSON.stringify,
  crossTab: true,
  removeWhen: (v) => Object.keys(v).length === 0,
})

export function beginRevival(vessel: string) {
  store.set({ ...parse(JSON.stringify(store.get())), [vessel]: Date.now() })
}

export function endRevival(vessel: string) {
  const { [vessel]: ended, ...rest } = store.get()
  if (ended !== undefined) store.set(rest)
}

// useRevival is when vessel was asked back, while its chat still waits for it.
export function useRevival(vessel: string | undefined): number | undefined {
  const all = store.use()
  return vessel ? all[vessel] : undefined
}

// revivalSpawning is a revival so recent that its vessel may not exist yet.
export function revivalSpawning(startedAt: number | undefined, now = Date.now()): boolean {
  return startedAt !== undefined && now - startedAt < SPAWN_GRACE_MS
}
