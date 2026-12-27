import { agentCatalog, harnessEntry, modelProvider, providerEntry } from '@/lib/agentCatalog'
import type { Session } from '@/api/types'

// The model backend a session runs on: a ProviderEntry id (lib/agentCatalog), for grouping and
// labels; what a create call writes to spec.provider is the entry's vesselProvider.
export type Provider = string

// The agent binary in the vessel's tmux pane (spec.harness), and the picker's top axis; '' is unknown.
export type Harness = string

// harnessOptions is the picker's top axis: the agent binaries a vessel's pane can run here, in
// rail order (lib/agentCatalog). The provider is derived from the chosen model id.
export function harnessOptions(): { value: Harness; label: string }[] {
  return agentCatalog().harnesses.map((h) => ({ value: h.id, label: h.label }))
}

// AccountAgents is what the caller's own credentials can launch, by harness and provider id —
// assembled by useAccountAgents from each agent's own hook; an id left out is available.
export interface AccountAgents {
  harnesses: Record<string, Availability>
  providers: Record<string, Availability>
}

// Availability is a state plus the words that go with it. `detail` is the rail
// subtitle — what distinguishes the harness when it runs, what is missing when
// it doesn't — and `fix` is the full sentence for the blocked panel. A reason
// that lives only in a `title` attribute is unreachable on touch, which is how
// a harness row came to look selectable to accounts that could never start it.
export interface Availability {
  ok: boolean
  detail: string
  fix?: string
}

// harnessAvailability answers whether this account can start a harness, from its own hook; an id
// this deployment does not serve (a module switched off) never runs, and one its hook leaves out always does.
export function harnessAvailability(h: Harness, a: AccountAgents): Availability {
  if (!harnessEntry(h)) {
    return { ok: false, detail: 'switched off here', fix: 'This agent is switched off on this deployment.' }
  }
  return a.harnesses[h] ?? { ok: true, detail: '' }
}

// providerAvailability answers it one level down, per provider tab; `fix` feeds the blocked pane
// that renders instead of a model list the account could never launch.
export function providerAvailability(p: Provider, a: AccountAgents): Availability {
  return a.providers[p] ?? { ok: true, detail: '' }
}

// firstAvailableHarness is the fallback for a stored preference this account
// can't launch — a revoked credential, or a preference set on another account.
// '' when this account can launch none.
export function firstAvailableHarness(a: AccountAgents): Harness {
  return agentCatalog().harnesses.find((h) => harnessAvailability(h.id, a).ok)?.id ?? ''
}

// defaultModelForHarness is what a harness launches on with nothing pinned: "" only for a harness
// whose pod resolves it (HarnessEntry.launchDefault).
export function defaultModelForHarness(h: Harness): string {
  return harnessEntry(h)?.defaultModel ?? ''
}

// sessionHarness is the harness a session runs; '' when it names none.
export function sessionHarness(session?: { harness?: Harness }): Harness {
  return session?.harness ?? ''
}

// A pickable model. `label` is the long form the plain <select>s render;
// `short` and `blurb` are what the ModelPicker rows show — a blurb is optional
// and only present where we can say something true about the model, since an
// invented one-liner is worse than a bare name.
export interface ModelOption {
  value: string
  label: string
  short: string
  blurb?: string
}

// Effort is the harness's reasoning dial: '' sends no level at all, which leaves
// the model on its own default.
export type Effort = '' | 'low' | 'medium' | 'high' | 'xhigh' | 'max' | 'ultracode'

// A pickable effort. `label` is the row's name, `blurb` what the level buys —
// present only where we can say something true about it.
export interface EffortOption {
  value: Effort
  label: string
  blurb?: string
}

// EFFORTS is the ladder, weakest first. It mirrors pkg/vesselspec.Efforts — the
// gateway rejects a level that isn't on it.
export const EFFORTS: EffortOption[] = [
  { value: '', label: 'Default', blurb: "the model's own effort" },
  { value: 'low', label: 'Low', blurb: 'quickest turns' },
  { value: 'medium', label: 'Medium' },
  { value: 'high', label: 'High' },
  { value: 'xhigh', label: 'Extra high' },
  { value: 'max', label: 'Max', blurb: 'deepest reasoning' },
  { value: 'ultracode', label: 'Ultracode', blurb: 'xhigh · orchestrates workflows itself' },
]

// parseEffort reads a stored level back into the ladder; anything off it — a
// retired level, a hand-edited preference — falls back to the model's default.
export function parseEffort(value?: string | null): Effort {
  const found = EFFORTS.find((e) => e.value === value)
  return found ? found.value : ''
}

// effortOption resolves what a trigger or row renders for a level.
export function effortOption(effort: Effort): EffortOption {
  return EFFORTS.find((e) => e.value === effort) ?? EFFORTS[0]
}

// providerLabel names a backend the way the picker's tabs and subtitles do —
// by the company billed, not the model family ("OpenAI", not "GPT").
export function providerLabel(p: Provider): string {
  return providerEntry(p)?.label ?? p
}

// harnessLabel is the full display name of an agent binary, for the surfaces
// that have only the value in hand (trigger subtitles, favorite rows and chips).
export function harnessLabel(h: Harness): string {
  return harnessEntry(h)?.label ?? (h || 'Unknown agent')
}

// providerForModel derives the backend a model id runs on: the provider that owns it, or ''.
export function providerForModel(model: string): Provider {
  return modelProvider(model)?.id ?? ''
}

// VesselProvider is spec.provider (an OpenRouter backend travels in the model id instead).
export type VesselProvider = string

// vesselProviderForModel is what a create call sends ('' lets the gateway derive it from the harness);
// providerForModel is the UI's grouping and includes values the CRD enum would reject.
export function vesselProviderForModel(model: string): VesselProvider {
  return modelProvider(model)?.vesselProvider ?? ''
}

// A ModelGroup is one provider's models under a harness, with the label the
// picker's sub-header shows; a catalog provider may split its list into a
// pinned group and everything else.
export interface ModelGroup {
  provider: Provider
  label: string
  models: ModelOption[]
}

// A ProviderConfig is one valid harness x backend pairing — the picker's second
// axis. The list per harness is the same matrix the create call accepts, stated
// as data rather than re-derived from model ids, so the picker can render a tab
// for a backend even while its model list is still loading (OpenRouter) or its
// credential is missing (the tab then explains the fix instead of vanishing).
export interface ProviderConfig {
  provider: Provider
  label: string
  // How the harness reaches this backend — the tab's quiet suffix.
  tag: string
  // catalog marks the OpenRouter tabs: the model space is fetched, not written
  // down, and the pane leads with search.
  catalog?: boolean
}

// providerConfigsForHarness returns the backends a harness can launch on, in
// display order: every provider that lists the harness, with its tag there.
export function providerConfigsForHarness(h: Harness): ProviderConfig[] {
  return agentCatalog().providers.flatMap((p) => {
    const under = p.harnesses.find((x) => x.harness === h)
    return under ? [{ provider: p.id, label: p.label, tag: under.tag, catalog: p.catalog }] : []
  })
}

// Catalogs are the fetched model lists the picker loaded, by provider id.
export type Catalogs = Record<string, unknown>

function callProvider<T>(providerId: string, point: string, fn: () => T, fallback: T): T {
  try {
    return fn()
  } catch (err) {
    console.error(`[poseidon] provider "${providerId}" ${point} failed`, err)
    return fallback
  }
}

// modelGroupsForProvider returns the groups one provider tab lists under a
// harness. A catalog tab may stack several (Popular + the full catalog).
export function modelGroupsForProvider(h: Harness, p: Provider, catalogs?: Catalogs): ModelGroup[] {
  const entry = providerEntry(p)
  if (!entry) return []
  return callProvider(entry.id, 'groups', () => entry.groups(h, catalogs?.[p]), [])
}

// modelGroupsForHarness returns every model group a harness offers, in display
// order — the provider configs flattened. The narrow layout renders this
// directly (it has no tab strip); the wide layout goes through
// modelGroupsForProvider per tab.
export function modelGroupsForHarness(h: Harness, catalogs?: Catalogs): ModelGroup[] {
  return providerConfigsForHarness(h).flatMap((c) => modelGroupsForProvider(h, c.provider, catalogs))
}

// modelsForHarness flattens the groups — for the plain lookups (trigger label,
// default resolution) that don't care about the provider split.
export function modelsForHarness(h: Harness, catalogs?: Catalogs): ModelOption[] {
  return modelGroupsForHarness(h, catalogs).flatMap((g) => g.models)
}

// modelOptionFor resolves what a trigger or chip renders for a (harness, model)
// pair. "" is the harness default, and naming it "Default" tells the reader
// nothing about what they're talking to — so it renders as the model it
// actually resolves to. An unknown id (one retired from the list while a chat
// still runs on it, or an OpenRouter id while the catalog is still loading)
// falls back to a compacted form of the id itself rather than a wrong name.
export function modelOptionFor(h: Harness, model: string, catalogs?: Catalogs): ModelOption {
  if (!h && !model) {
    return { value: '', label: 'No agent available', short: 'No agent' }
  }
  const options = modelsForHarness(h, catalogs)
  const known = options.find((m) => m.value === model)
  if (known?.value) return known
  const id = effectiveModel(model, h).id
  if (!id) {
    const fallbackId = defaultModelForHarness(h)
    if (fallbackId) {
      return options.find((m) => m.value === fallbackId) ?? { value: model, label: fallbackId, short: modelShortLabel(fallbackId) }
    }
    const label = harnessLabel(h)
    return { value: model, label, short: label }
  }
  return (
    options.find((m) => m.value === id) ?? { value: model, label: id, short: modelShortLabel(id) }
  )
}

// chatModel resolves the raw model a chat runs on: its live override (session.chats by chat id;
// no chat = the vessel's own chat), else a recorded snapshot's pane-keyed override, else the
// launch model. A present-but-empty override is an explicit "default" and wins as ''.
export function chatModel(chat: ChatRef | undefined, agent: ChatAgent | undefined): string | undefined {
  return chatOverride(chat, agent?.chats, agent?.chat, agent?.sessionModels, 'model') ?? agent?.model
}

// ChatRef names a chat by its id (live state) and its pane (a recorded snapshot's key).
type ChatRef = { id?: string; sessionKey?: string }

function chatOverride(
  chat: ChatRef | undefined,
  live: Session['chats'],
  ownChat: string | undefined,
  byPane: Record<string, string> | undefined,
  field: 'model' | 'effort',
): string | undefined {
  const id = chat ? chat.id : ownChat
  const own = id ? live?.[id]?.[field] : undefined
  if (own !== undefined) return own
  const pane = chat?.sessionKey ?? ''
  return byPane && pane in byPane ? byPane[pane] : undefined
}

// chatEffort resolves a chat's reasoning effort the way chatModel resolves its model; a
// present-but-empty override is an explicit "the model's own default" and returns ''.
export function chatEffort(chat: ChatRef | undefined, agent: ChatAgent | undefined): Effort {
  return parseEffort(chatOverride(chat, agent?.chats, agent?.chat, agent?.sessionEfforts, 'effort') ?? agent?.effort)
}

// ChatAgent is what a chat's agent runs on: its live session, or once its host is gone, what a module recorded.
// A recorded snapshot keys its overrides by pane (sessionKey) in sessionModels/sessionEfforts.
export type ChatAgent = Partial<Pick<Session, 'model' | 'effort' | 'harness' | 'chat' | 'chats'>> & {
  sessionModels?: Record<string, string>
  sessionEfforts?: Record<string, string>
}

// chatModelLabel names the model a chat runs on, or its agent when only that is known; '' when nothing is.
export function chatModelLabel(chat: ChatRef, agent?: ChatAgent): string {
  if (!agent) return ''
  const harness = sessionHarness(agent)
  const id = effectiveModel(chatModel(chat, agent), harness).id
  return id ? modelShortLabel(id) : harnessLabel(harness)
}

// effectiveModel resolves the model a chat actually runs on: the pinned id when
// one was set, otherwise its harness's launch default flagged as such ('' when
// the harness has none). Callers render the id and, when isDefault, a "(default)" hint.
export function effectiveModel(model: string | undefined, harness: Harness): { id: string; isDefault: boolean } {
  const id = model?.trim()
  return id ? { id, isDefault: false } : { id: harnessEntry(harness)?.launchDefault ?? '', isDefault: true }
}

export function contextWindow(model: string): number | undefined {
  const owner = modelProvider(model)
  if (!owner?.contextWindow) return undefined
  return callProvider(owner.id, 'contextWindow', () => owner.contextWindow!(model), undefined)
}

// modelShortLabel compacts a model id into a header-friendly label through its
// provider's shortLabel; an id no provider shortens is shown verbatim.
export function modelShortLabel(id: string): string {
  const owner = modelProvider(id)
  if (owner?.shortLabel) {
    const label = callProvider(owner.id, 'shortLabel', () => owner.shortLabel!(id), '')
    if (label) return label
  }
  return id
}
