import type {
  AgentContribution,
  Contributor,
  CredentialSlotEntry,
  HarnessCaps,
  HarnessEntry,
  ProviderEntry,
} from '@/modules/types'
import { Bot } from 'lucide-react'
import { agentContributions, contributors, credentialContributions, safeCall, switchedOffAgents } from '@/modules/slots'
import { readRuntimeConfig } from '@/lib/runtimeConfig'

// The agents a vessel can run on (docs/design/modules.md, "Agents"): what enabled modules contribute,
// plus a plain entry for each harness the gateway serves that none does. Built on first use, never at import.

export interface AgentCatalog {
  harnesses: HarnessEntry[]
  providers: ProviderEntry[]
  // Every contribution, in a fixed order for the page load (their hooks run in it).
  contributions: AgentContribution[]
  credentials: CredentialSlotEntry[]
}

const byOrder = <T extends { order: number }>(a: T, b: T) => a.order - b.order

const catalogs = new WeakMap<Contributor[], AgentCatalog>()

// After every contributed harness, so a module's own entry always leads the rail.
const SERVED_ORDER = 1000

function describeServedHarnesses(contributed: HarnessEntry[]): HarnessEntry[] {
  const served = readRuntimeConfig().harnesses ?? []
  return served
    .filter((s) => !contributed.some((h) => h.id === s.id))
    .map((s, i) => ({
      id: s.id,
      label: s.id,
      order: SERVED_ORDER + i,
      defaultModel: '',
      launchDefault: s.defaultModel ?? '',
      tint: 'var(--text-muted)',
      Glyph: Bot,
    }))
}

export function agentCatalog(from: Contributor[] = contributors()): AgentCatalog {
  const cached = catalogs.get(from)
  if (cached) return cached
  const all = agentContributions(from)
  const contributed = all.flatMap((a) => a.harnesses ?? [])
  const catalog: AgentCatalog = {
    harnesses: [...contributed, ...describeServedHarnesses(contributed)].sort(byOrder),
    providers: all.flatMap((a) => a.providers ?? []).sort(byOrder),
    contributions: all,
    credentials: [...credentialContributions(from)].sort(byOrder),
  }
  catalogs.set(from, catalog)
  return catalog
}

export function harnessEntry(id: string, from?: Contributor[]): HarnessEntry | undefined {
  return agentCatalog(from).harnesses.find((h) => h.id === id)
}

const NO_CAPS: HarnessCaps = {}

// What core offers on a harness's sessions; none for an unknown or switched-off one.
export function harnessCaps(id: string, from?: Contributor[]): HarnessCaps {
  return harnessEntry(id, from)?.caps ?? NO_CAPS
}

export function providerEntry(id: string, from?: Contributor[]): ProviderEntry | undefined {
  return agentCatalog(from).providers.find((p) => p.id === id)
}

function ownsModel(p: ProviderEntry, model: string): boolean {
  return safeCall(p.id, 'provider.owns', () => p.owns(model), false)
}

// The provider that owns a model id, the first by order; an id none owns has no provider.
export function modelProvider(model: string, from?: Contributor[]): ProviderEntry | undefined {
  return agentCatalog(from).providers.find((p) => ownsModel(p, model))
}

// Whether a model id belongs to a module switched off here: a pin that can no longer launch.
export function modelSwitchedOff(model: string): boolean {
  return switchedOffAgents().some((a) => a.providers?.some((p) => ownsModel(p, model)))
}

// The credential slot a refused create call names: the one whose errors list its 428 code.
export function credentialSlotFor(e: { status: number; code: string }, from?: Contributor[]): string | undefined {
  if (e.status !== 428) return undefined
  return agentCatalog(from).credentials.find((s) => s.errors?.includes(e.code))?.id
}
