import { readRuntimeConfig } from '@/lib/runtimeConfig'
import type { PoseidonModule } from './types'

// Every dashboard module compiled into this build, once modules/install.ts ran; [] before. The registry never
// imports the modules itself: a module imports the sdk, which reaches this file, so that would be a cycle.
export let MODULES: PoseidonModule[] = []

// installModules is modules/install.ts's alone; a test may call it with its own list before anything reads the
// registry, whose readers (nav, slots) keep what they read first.
export function installModules(mods: PoseidonModule[]) {
  MODULES = mods
}

// enabledModules are the ones this deployment switched on and running: the runtime config's list,
// which the gateway always sends and dev tooling fills in (mock/server.ts). Without one, none is on.
export function enabledModules(enabled = readRuntimeConfig().modules): PoseidonModule[] {
  if (!Array.isArray(enabled)) return []
  return MODULES.filter((m) => enabled.includes(m.id))
}

// failedModules are compiled in and enabled, but failed gateway boot; their routes say temporarily unavailable.
export function failedModules(failed = readRuntimeConfig().failedModules): PoseidonModule[] {
  if (!Array.isArray(failed)) return []
  return MODULES.filter((m) => failed.includes(m.id))
}

// disabledModules are compiled in but switched off here; their routes say so.
export function disabledModules(enabled = readRuntimeConfig().modules): PoseidonModule[] {
  const on = new Set(enabledModules(enabled))
  return MODULES.filter((m) => !on.has(m))
}
