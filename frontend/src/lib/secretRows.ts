import { ApiError } from '@/api/client'
import { useDeleteSecret, usePacks, useSecrets, useSetSecret } from '@/api/hooks'
import type { SecretEntry, SecretTarget } from '@/api/types'
import { toLayers } from '@/lib/layers'

export const NAME = /^[A-Za-z_][A-Za-z0-9_]*$/

export const toName = (s: string) => s.trim().replace(/[\s.-]+/g, '_').toUpperCase()

// The two stacks the gateway resolves: sessions get user > org, and a write run gets its session env
// with each name replaced by user-run > org-run. So an org run value beats your own session value in runs.
export interface SecretRow {
  name: string
  session?: SecretEntry
  run?: SecretEntry
  sessionBelow?: SecretEntry
  sessionAbove?: SecretEntry
  runBelow?: SecretEntry
}

export type RunState =
  | { kind: 'own'; hint: string }
  | { kind: 'inherited'; hint: string; from: string }
  | { kind: 'same' }
  | { kind: 'none' }

export function runStateOf(row: SecretRow, lowerLabel: string): RunState {
  if (row.run) return { kind: 'own', hint: row.run.hint }
  if (row.runBelow) return { kind: 'inherited', hint: row.runBelow.hint, from: lowerLabel }
  if (row.session || row.sessionBelow) return { kind: 'same' }
  return { kind: 'none' }
}

const targetOf = (e: SecretEntry): SecretTarget => e.target ?? 'session'

// pick prefers a value set in Settings over infrastructure's for the same layer, as the gateway does.
function pick(all: SecretEntry[], name: string, layer: string, target: SecretTarget) {
  const found = all.filter((e) => e.name === name && e.layer === layer && targetOf(e) === target)
  return found.find((e) => e.source !== 'managed') ?? found[0]
}

// useLayerSecrets is one layer's own secrets as rows, each with what the layers below and above do to it.
export function useLayerSecrets(layer: string) {
  const { data, error, isLoading } = useSecrets()
  const packs = usePacks()
  const orgLabel = toLayers(packs.data?.packs ?? []).find((l) => l.secretKey === 'org')?.label ?? 'Org'
  const all = data?.secrets ?? []
  const below = layer === 'user' ? 'org' : undefined
  const above = layer === 'org' ? 'user' : undefined
  const names = [...new Set(all.filter((e) => e.layer === layer).map((e) => e.name))].sort()
  const rows: SecretRow[] = names.map((name) => ({
    name,
    session: pick(all, name, layer, 'session'),
    run: pick(all, name, layer, 'run'),
    sessionBelow: below && pick(all, name, below, 'session'),
    sessionAbove: above && pick(all, name, above, 'session'),
    runBelow: below && pick(all, name, below, 'run'),
  }))
  const suggestions = below ? [...new Set(all.filter((e) => e.layer === below).map((e) => e.name))].filter((n) => !names.includes(n)).sort() : []
  return {
    rows,
    suggestions,
    canWrite: data?.writable.includes(layer) ?? false,
    layerLabel: layer === 'user' ? 'You' : orgLabel,
    lowerLabel: orgLabel,
    error,
    isLoading,
  }
}

// useSecretSlot writes one value slot: a layer's session value or its write-run value.
export function useSecretSlot(layer: string) {
  const set = useSetSecret()
  const del = useDeleteSecret()
  return {
    busy: set.isPending || del.isPending,
    save: (name: string, target: SecretTarget, value: string) => set.mutateAsync({ layer, name, target, value }),
    clear: (name: string, target: SecretTarget) => del.mutateAsync({ layer, name, target }),
  }
}

export function errorText(e: unknown) {
  return e instanceof ApiError ? e.message : 'Save failed. Please try again.'
}
