import { Check } from 'lucide-react'
import { allThemes, systemSwatch, useTheme } from '@/lib/theme'
import { cn } from '@/lib/utils'

export function ThemeSettings() {
  const { preference, setTheme } = useTheme()

  return (
    <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
      {[{ id: 'system', label: 'System', swatch: systemSwatch() }, ...allThemes()].map((option) => {
        const selected = preference === option.id
        return (
          <button
            key={option.id}
            type="button"
            aria-pressed={selected}
            onClick={() => setTheme(option.id)}
            className={cn(
              'relative overflow-hidden rounded-xl border p-3 text-left transition-colors',
              selected
                ? 'border-primary ring-1 ring-primary'
                : 'border-border-hairline hover:border-border-strong',
            )}
          >
            <span
              aria-hidden="true"
              className="mb-3 block h-12 rounded-lg border border-border-strong"
              style={{ background: option.swatch }}
            />
            <span className="type-ui font-medium text-text-strong">{option.label}</span>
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
