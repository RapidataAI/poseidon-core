import { Check } from 'lucide-react'
import { pickableLayouts, setLayout, useChosenLayout } from '@/lib/layout'
import { cn } from '@/lib/utils'

export function LayoutPicker() {
  const active = useChosenLayout().id
  return (
    <div className="grid gap-3 sm:grid-cols-2">
      {pickableLayouts().map((option) => {
        const selected = active === option.id
        return (
          <button
            key={option.id}
            type="button"
            aria-pressed={selected}
            onClick={() => setLayout(option.id)}
            className={cn(
              'relative rounded-xl border p-3 pr-9 text-left transition-colors',
              selected
                ? 'border-primary ring-1 ring-primary'
                : 'border-border-hairline hover:border-border-strong',
            )}
          >
            <span className="block type-ui font-medium text-text-strong">{option.label}</span>
            <span className="mt-1 block type-meta text-text-muted">{option.description}</span>
            {selected && (
              <span className="absolute right-2 top-2 flex size-5 items-center justify-center rounded-full bg-primary text-primary-foreground">
                <Check size={13} strokeWidth={3} />
              </span>
            )}
          </button>
        )
      })}
    </div>
  )
}
