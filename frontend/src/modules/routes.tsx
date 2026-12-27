import { Route } from 'react-router-dom'
import { registerRoutePrefetch } from '@/lib/lazyPage'
import { readRuntimeConfig } from '@/lib/runtimeConfig'
import { ModuleDisabledPage } from '@/pages/ModuleDisabledPage'
import { disabledModules, enabledModules } from './registry'
import { ModuleRouteBoundary } from './SlotBoundary'
import type { PoseidonModule } from './types'

export function moduleRoutes(enabled: PoseidonModule[] = enabledModules(), disabled: PoseidonModule[] = disabledModules()) {
  const failedIds = new Set(readRuntimeConfig().failedModules ?? [])
  for (const m of enabled) for (const r of m.routes) registerRoutePrefetch(r.path, r.element)
  return [
    ...enabled.flatMap((m) =>
      m.routes.map((r) => (
        <Route
          key={r.path}
          path={r.path}
          element={
            <ModuleRouteBoundary moduleId={m.id} title={m.title}>
              {r.element}
            </ModuleRouteBoundary>
          }
        />
      )),
    ),
    ...disabled.flatMap((m) =>
      m.routes.map((r) => <Route key={r.path} path={r.path} element={<ModuleDisabledPage title={m.title} failed={failedIds.has(m.id)} />} />),
    ),
  ]
}
