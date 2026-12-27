import { useSyncExternalStore } from 'react'
import { ls } from '@/lib/storage'

// The sidebar's folds, one store for core's sections and every renderer's groups. Keys: a section's id,
// `week:<key>` for a date group, `pin-group:<id>` for a renderer's group. Only a fold the reader
// changed is stored, as open or closed, so a rule that changes a section's default still applies.
const KEY = 'sidebarFolds'
let raw: string | null = null
let cached: Record<string, boolean> = {}
const listeners = new Set<() => void>()

// current re-reads storage only when its text changed, so another tab's folds show up too.
function current(): Record<string, boolean> {
  const next = ls.get(KEY)
  if (next !== raw) {
    raw = next
    try {
      const v = JSON.parse(next ?? '{}')
      cached = v && typeof v === 'object' && !Array.isArray(v) ? v : {}
    } catch {
      cached = {}
    }
  }
  return cached
}

function subscribe(fn: () => void) {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

// setSidebarFold opens or closes key; a value equal to defaultOpen forgets it.
export function setSidebarFold(key: string, open: boolean, defaultOpen: boolean) {
  const next = { ...current() }
  if (open === defaultOpen) delete next[key]
  else next[key] = open
  ls.set(KEY, JSON.stringify(next))
  for (const fn of listeners) fn()
}

// sidebarFoldOpen is key's state outside React.
export function sidebarFoldOpen(key: string, defaultOpen: boolean): boolean {
  return current()[key] ?? defaultOpen
}

// useSidebarFold is whether key is open, and how to flip it.
export function useSidebarFold(key: string, defaultOpen: boolean): [open: boolean, toggle: () => void] {
  const open = useSyncExternalStore(subscribe, () => current()[key] ?? defaultOpen)
  return [open, () => setSidebarFold(key, !open, defaultOpen)]
}

// useSidebarFolds is every fold the reader changed, for a view that redraws when any of them does.
export function useSidebarFolds(): Readonly<Record<string, boolean>> {
  return useSyncExternalStore(subscribe, current)
}
