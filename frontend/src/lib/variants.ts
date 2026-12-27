import { useEffect, useSyncExternalStore } from 'react'
import { useSearchParams } from 'react-router-dom'

// A design variant is a URL flag (?nav=b) a page reads to render one option of a mock-up;
// VariantSwitcher flips it in place. Off outside a dev build, so a stray flag renders as shipped.

export interface VariantOption {
  id: string
  label: string
}

export interface VariantFlag {
  key: string
  options: VariantOption[]
}

const flags = new Map<string, { flag: VariantFlag; refs: number }>()
const listeners = new Set<() => void>()
let snapshot: VariantFlag[] = []

function publish() {
  snapshot = [...flags.values()].map((f) => f.flag)
  for (const l of listeners) l()
}

function register(flag: VariantFlag): () => void {
  const held = flags.get(flag.key)
  flags.set(flag.key, { flag, refs: (held?.refs ?? 0) + 1 })
  publish()
  return () => {
    const now = flags.get(flag.key)
    if (!now) return
    if (now.refs > 1) flags.set(flag.key, { ...now, refs: now.refs - 1 })
    else flags.delete(flag.key)
    publish()
  }
}

export function normalize(options: (string | VariantOption)[]): VariantOption[] {
  return options.map((o) => (typeof o === 'string' ? { id: o, label: o.toUpperCase() } : o))
}

// useVariant is the option ?<key>= picks, or null for the page as shipped.
export function useVariant(key: string, options: (string | VariantOption)[]): string | null {
  const [params] = useSearchParams()
  const list = normalize(options)
  const sig = JSON.stringify(list)
  useEffect(() => (import.meta.env.DEV ? register({ key, options: JSON.parse(sig) }) : undefined), [key, sig])
  if (!import.meta.env.DEV) return null
  const v = params.get(key)
  return list.some((o) => o.id === v) ? v : null
}

// useVariantFlags is every flag a mounted page reads, for the switcher.
export function useVariantFlags(): VariantFlag[] {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l)
      return () => listeners.delete(l)
    },
    () => snapshot,
  )
}
