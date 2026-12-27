import { persistedStore } from '@/lib/storage'
import { allThemes, useBroughtLayout } from '@/lib/theme'
import { coreLayouts } from '@/layouts/tide'
import { layoutContributions } from '@/modules/slots'
import type { Layout } from '@/modules/types'

// Stored layout id; null until picked, which leaves the default to the modules.
const store = persistedStore<string | null>('layout', {
  parse: (raw) => raw,
  serialize: (v) => v ?? '',
  crossTab: true,
})

export function setLayout(id: string) {
  store.set(id)
}

// Core's layouts, then the enabled modules'.
function allLayouts(): Layout[] {
  return [...coreLayouts(), ...layoutContributions()]
}

// A module's default layout wins over core's Tide.
function defaultLayout(): Layout {
  const pickable = pickableLayouts()
  return pickable.find((l) => l.default && !coreLayouts().includes(l)) ?? pickable.find((l) => l.default) ?? coreLayouts()[0]
}

// Every layout but those a theme brings, which come only with their theme.
export function pickableLayouts(): Layout[] {
  const brought = new Set(allThemes().map((t) => t.layout))
  return allLayouts().filter((l) => !brought.has(l.id))
}

// The chosen layout while core or an enabled module offers it, else the default. A choice no
// longer offered (the classic 'default', a switched-off module's) stays stored, so a module's returns with it.
export function useChosenLayout(): Layout {
  const id = store.use()
  return pickableLayouts().find((l) => l.id === id) ?? defaultLayout()
}

export function useThemeLayout(): Layout | undefined {
  const id = useBroughtLayout()
  return id ? allLayouts().find((l) => l.id === id) : undefined
}

// Every layout drawn right now: the chosen frame and a theme's own around it.
export function useDrawnLayouts(): string[] {
  const brought = useThemeLayout()?.id
  const chosen = useChosenLayout().id
  return brought ? [chosen, brought] : [chosen]
}

export function layoutLabel(id: string): string {
  return allLayouts().find((l) => l.id === id)?.label ?? id
}

// The layout on screen: the theme's own while it brings one, else the chosen one.
export function useActiveLayout(): Layout {
  const brought = useThemeLayout()
  const chosen = useChosenLayout()
  return brought ?? chosen
}
