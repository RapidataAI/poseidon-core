import { useState } from 'react'
import {
  defaultModelForHarness,
  firstAvailableHarness,
  harnessAvailability,
  parseEffort,
  providerAvailability,
  providerForModel,
  type AccountAgents,
  type Effort,
  type Harness,
} from '@/lib/providers'
import { useAccountAgents } from '@/lib/useAccountAgents'
import { ls } from '@/lib/storage'
import { harnessEntry, modelSwitchedOff } from '@/lib/agentCatalog'
import { defaultHarness } from '@/lib/runtimeConfig'

// LaunchTarget is the agent a not-yet-spawned vessel will run: the harness (the
// binary in its pane), the model and its effort, plus the pinned default the
// pick started from. Everything a surface needs to render a ModelPicker + FavoriteChips and
// send a create call.
export interface LaunchTarget {
  agents: AccountAgents
  harness: Harness
  model: string
  // The reasoning effort the vessel launches at. Picking one is for this launch
  // only; a new surface opens on the pinned effort, never the last one picked.
  effort: Effort
  // The model stored as this harness's default, for the picker's pin state.
  pinnedModel: string
  pinnedEffort: Effort
  select: (harness: Harness, model: string) => void
  selectEffort: (effort: Effort) => void
  // Stores the current model as the harness's default, and the current effort
  // as everyone's. Only meaningful where the surface offers "set as default".
  pin: () => void
}

// useLaunchTarget owns the harness/model selection every spawn surface makes: seed from the
// pinned defaults, fall back off what this account can't launch, reset the model on a harness change.
// Without `persist` (a module's one-off launch) a choice never changes what a new chat opens on.
export function useLaunchTarget({ persist = false }: { persist?: boolean } = {}): LaunchTarget {
  const agents = useAccountAgents()
  // Not the 'effort' key: that one holds the last level picked, which must
  // never reach the next chat.
  const [pinnedEffort, setPinnedEffort] = useState<Effort>(() => parseEffort(ls.get('effort.pinned')))
  const [effort, selectEffort] = useState<Effort>(pinnedEffort)
  const [harness, setHarness] = useState<Harness>(() => {
    const stored = ls.get('harness')
    return stored && harnessEntry(stored) ? stored : defaultHarness()
  })
  // A stored preference this account can't launch — a harness missing its
  // enrolment or key — falls back to one it can, so the surface always works.
  const activeHarness: Harness = harnessAvailability(harness, agents).ok
    ? harness
    : firstAvailableHarness(agents)

  // Per-harness default model, persisted under model.<harness>; a pin whose backend is unreachable
  // here (a revoked credential, a module switched off) falls back to the launch default.
  const harnessDefault = (h: Harness) => {
    const stored = ls.get(`model.${h}`) || defaultModelForHarness(h)
    if (modelSwitchedOff(stored) || !providerAvailability(providerForModel(stored), agents).ok) return ''
    return stored
  }
  const [pinnedModel, setPinnedModel] = useState<string>(() => harnessDefault(activeHarness))
  const [model, setModel] = useState<string>(() => harnessDefault(activeHarness))
  // Reset the model to the harness's default whenever the active harness changes, adjusting state
  // during render (react.dev) so the async fallback to another harness applies before paint.
  const [lastHarness, setLastHarness] = useState(activeHarness)
  if (activeHarness !== lastHarness) {
    setLastHarness(activeHarness)
    const d = harnessDefault(activeHarness)
    setPinnedModel(d)
    setModel(d)
  }

  // Selecting owns the harness switch, and advances lastHarness so the render-time reset (meant for
  // the async fallback) never overwrites the model the user just chose.
  const select = (h: Harness, m: string) => {
    if (h !== activeHarness) {
      setHarness(h)
      if (persist) ls.set('harness', h)
      setLastHarness(h)
      setPinnedModel(harnessDefault(h))
    }
    setModel(m)
  }

  const pin = () => {
    ls.set(`model.${activeHarness}`, model)
    ls.set('effort.pinned', effort)
    setPinnedModel(model)
    setPinnedEffort(effort)
  }

  return { agents, harness: activeHarness, model, effort, pinnedModel, pinnedEffort, select, selectEffort, pin }
}
