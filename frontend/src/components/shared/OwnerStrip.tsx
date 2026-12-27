import { Avatar } from '@/components/Avatar'
import { cn } from '@/lib/utils'

export interface OwnerOption {
  key: string
  name?: string
  email?: string
}

// OwnerStrip is the shared per-owner avatar selector — an owner filter
// (multi-select, dims unselected once any is picked) and the Inbox owner-switcher
// (single-select "view as") render the same control through it. The selection
// model is left to the caller via isSelected/onPick so it serves both.
export function OwnerStrip({
  owners,
  isSelected,
  onPick,
  dimUnselected = false,
}: {
  owners: OwnerOption[]
  isSelected: (key: string) => boolean
  onPick: (key: string) => void
  // dimUnselected fades non-selected avatars once any is selected (a filter's
  // "filtering to these owners" affordance). The single-select switcher leaves
  // it off so the unpicked owners stay fully legible.
  dimUnselected?: boolean
}) {
  if (owners.length === 0) return null
  const anySelected = owners.some((o) => isSelected(o.key))
  return (
    <div className="flex flex-wrap items-center gap-1.5 pl-1">
      {owners.map((o) => {
        const selected = isSelected(o.key)
        return (
          <button
            key={o.key}
            onClick={() => onPick(o.key)}
            title={o.name || o.email || o.key}
            aria-pressed={selected}
            className={cn(
              'rounded-full transition-opacity',
              selected
                ? 'ring-2 ring-primary ring-offset-2 ring-offset-surface-app'
                : dimUnselected && anySelected
                  ? 'opacity-40 hover:opacity-100'
                  : 'hover:opacity-80',
            )}
          >
            <Avatar name={o.name} email={o.email} sizePx={30} />
          </button>
        )
      })}
    </div>
  )
}
