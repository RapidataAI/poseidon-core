import type { AccountAgents } from '@/lib/providers'
import { agentCatalog } from '@/lib/agentCatalog'
import { useIsolatedAccountAgents } from '@/modules/hookContexts'

// useAccountAgents is what the caller's credentials can launch, from each agent's own hook; inside
// ModuleHooksProvider those hooks run in per-module SlotBoundaries, with a direct fallback for tests.
export function useAccountAgents(): AccountAgents {
  const isolated = useIsolatedAccountAgents()
  const out: AccountAgents = { harnesses: {}, providers: {} }
  if (isolated) return isolated
  for (const c of agentCatalog().contributions) {
    if (!c.useAvailability) continue
    const a = c.useAvailability()
    Object.assign(out.harnesses, a.harnesses)
    Object.assign(out.providers, a.providers)
  }
  return out
}
