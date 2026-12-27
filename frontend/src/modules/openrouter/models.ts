import type { ModelGroup, ModelOption } from '@/lib/providers'
import type { OpenCodeEndpoint, OpenRouterModel } from './types'

// OPENROUTER_PREFIX is the provider segment OpenCode resolves a model under.
// Every id the picker writes for the opencode harness carries it, and the
// in-pod deliver helper splits on the FIRST slash only — so an OpenRouter
// vendor id keeps its own slashes ("openrouter/anthropic/claude-opus-5" →
// provider "openrouter", model "anthropic/claude-opus-5").
export const OPENROUTER_PREFIX = 'openrouter/'

// openRouterModelId turns an OpenRouter catalog id into the id a session
// stores. Never build this by hand: it is the one place the prefix is applied.
export function openRouterModelId(id: string): string {
  return id.startsWith(OPENROUTER_PREFIX) ? id : OPENROUTER_PREFIX + id
}

// The model an opencode session launches with when none is picked. Must stay in
// step with POSEIDON_OPENCODE_DEFAULT_MODEL in gateway/modules/openrouter/image/bin/poseidon-opencode-deliver.sh:
// the pod falls back to its own copy when a session carries no usable id, and a
// drift between the two shows up as a session silently running a model the
// picker never offered.
export const OPENCODE_DEFAULT_MODEL = 'openrouter/anthropic/claude-opus-5'

// PINNED_OPENROUTER_MODELS are the ids surfaced above the full catalog, in this
// order. ~300 models is a search box, not a list, and a picker that makes the
// common case a search is a worse picker — these are the flagships a session is
// actually started on. An id that has left the catalog is simply not rendered,
// so this list going stale degrades to "no pinned row", never to a broken pick.
export const PINNED_OPENROUTER_MODELS = [
  'anthropic/claude-opus-5',
  'anthropic/claude-sonnet-5',
  'anthropic/claude-haiku-4.5',
  'openai/gpt-6.1-sol',
  'google/gemini-3.1-pro-preview',
  'x-ai/grok-4.6',
]

// priceLabel renders a model's prompt price the way a picker row can carry it:
// one number, USD per million input tokens. The completion price is the larger
// half of a real bill but the two track each other closely enough that showing
// both doubles the width for no extra decision.
function priceLabel(m: OpenRouterModel): string {
  if (m.free) return 'free'
  if (!m.promptPrice) return ''
  const p = m.promptPrice
  return `$${p < 1 ? p.toFixed(2) : p.toFixed(0)}/M in`
}

// contextLabel compacts a context window to "200K" / "1M".
function contextLabel(tokens: number): string {
  if (!tokens) return ''
  if (tokens >= 1_000_000) return `${Math.round(tokens / 100_000) / 10}M ctx`
  return `${Math.round(tokens / 1000)}K ctx`
}

// openRouterOption renders one catalog entry as a picker row. `short` drops the
// vendor because the group already implies it; `label` keeps it, since that is
// what a narrow <select> shows on its own.
export function openRouterOption(m: OpenRouterModel): ModelOption {
  const blurb = [contextLabel(m.contextLength), priceLabel(m)].filter(Boolean).join(' · ')
  return {
    value: openRouterModelId(m.id),
    label: m.name,
    short: m.id.includes('/') ? m.id.slice(m.id.indexOf('/') + 1) : m.id,
    blurb: blurb || undefined,
  }
}

// openRouterGroups splits the catalog into the pinned flagships and the rest.
//
// The empty-catalog case is not an error path: the picker renders while the
// fetch is still in flight, and an OpenCode session whose gateway cannot reach
// OpenRouter must still be able to pick SOMETHING. So an absent catalog falls
// back to the pinned ids alone, rendered from their own strings — the pick is
// still valid, because the id is resolved in the pod, not here.
export function openRouterGroups(models?: OpenRouterModel[]): ModelGroup[] {
  return catalogGroups(PINNED_OPENROUTER_MODELS, models)
}

function catalogGroups(pins: string[], models?: OpenRouterModel[]): ModelGroup[] {
  if (!models || models.length === 0) {
    return [
      {
        provider: 'openrouter',
        label: 'OpenRouter',
        models: pins.map((id) => ({
          value: openRouterModelId(id),
          label: id,
          short: id.slice(id.indexOf('/') + 1),
        })),
      },
    ]
  }
  const byId = new Map(models.map((m) => [m.id, m]))
  const pinned = pins.map((id) => byId.get(id)).filter(
    (m): m is OpenRouterModel => m !== undefined,
  )
  const pinnedIds = new Set(pinned.map((m) => m.id))
  const rest = models.filter((m) => !pinnedIds.has(m.id))
  const groups: ModelGroup[] = []
  if (pinned.length > 0) {
    groups.push({
      provider: 'openrouter',
      label: 'OpenRouter · popular',
      models: pinned.map(openRouterOption),
    })
  }
  groups.push({
    provider: 'openrouter',
    label: `OpenRouter · all ${rest.length}`,
    models: rest.map(openRouterOption),
  })
  return groups
}

// endpointGroups lists each deployment endpoint's models, OpenCode only; the group's provider is the endpoint's
// own id, which no account availability gates (an endpoint needs no OpenRouter key).
export function endpointGroups(endpoints?: OpenCodeEndpoint[]): ModelGroup[] {
  return (endpoints ?? []).map((ep) => ({
    provider: ep.id,
    label: ep.name || ep.id,
    models: ep.models.map((m) => ({
      value: `${ep.id}/${m.id}`,
      label: m.name || m.id,
      short: m.id,
      blurb: contextLabel(m.contextLength ?? 0) || undefined,
    })),
  }))
}
