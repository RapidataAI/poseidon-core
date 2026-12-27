import {
  harnessAvailability,
  harnessLabel,
  modelOptionFor,
  providerAvailability,
  providerForModel,
  providerLabel,
  type AccountAgents,
  type Harness,
} from '@/lib/providers'
import { useFavorites, favoriteKey } from '@/lib/favorites'
import { ProviderGlyph } from '@/components/chat/ProviderGlyph'
import { cn } from '@/lib/utils'

// The composer chips only ever show the first few favorites; past that the
// shortlist stops being "my usual configs at one tap" and starts being a second
// model list — the picker's Favorites pane is where the full list lives.
const MAX_CHIPS = 3

// FavoriteChips renders the user's shortlisted configurations as one-tap
// launch chips beside the composer's model picker. A favorite is a whole
// configuration (agent + model, the backend derived from the id), so tapping a
// chip is exactly a picker selection — same callback, same availability rules.
// A chip the account can't launch right now is disabled with the fix in its
// tooltip rather than hidden, matching the picker; the currently-selected
// config stays rendered (highlighted) so the strip doesn't reshuffle as you
// switch between chips. New-chat composer only: a running chat can't switch
// agents, which makes most chips dead weight there.
export function FavoriteChips({
  harness,
  model,
  agents,
  onSelect,
  className,
}: {
  harness: Harness
  model: string
  agents: AccountAgents
  onSelect: (harness: Harness, model: string) => void
  className?: string
}) {
  const favorites = useFavorites()
  if (favorites.length === 0) return null
  return (
    <div className={cn('flex min-w-0 items-center gap-1.5', className)}>
      {favorites.slice(0, MAX_CHIPS).map((f) => {
        const opt = modelOptionFor(f.harness, f.model)
        const active = f.harness === harness && f.model === model
        const hAvail = harnessAvailability(f.harness, agents)
        const pAvail = providerAvailability(providerForModel(f.model), agents)
        const blocked = !hAvail.ok ? hAvail : !pAvail.ok ? pAvail : undefined
        return (
          <button
            key={favoriteKey(f)}
            type="button"
            disabled={!!blocked}
            onClick={() => onSelect(f.harness, f.model)}
            title={
              blocked?.fix ??
              `${harnessLabel(f.harness)} · ${providerLabel(providerForModel(f.model))} · ${opt.label}`
            }
            className={cn(
              'inline-flex min-w-0 items-center gap-1.5 rounded-full border px-2.5 py-1 max-sm:py-2 type-ui font-medium disabled:cursor-not-allowed disabled:opacity-45',
              active
                ? 'border-primary/40 bg-surface-active text-primary'
                : 'border-border-hairline text-text-body enabled:hover:bg-surface-hover',
            )}
          >
            <ProviderGlyph provider={f.harness} size={13} className="flex-none" />
            <span className="truncate">{opt.short}</span>
          </button>
        )
      })}
    </div>
  )
}
