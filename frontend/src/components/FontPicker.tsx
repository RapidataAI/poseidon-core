import { Check } from 'lucide-react'
import {
  MONO_OPTIONS,
  SANS_OPTIONS,
  useFonts,
  type MonoFont,
  type SansFont,
} from '@/lib/fonts'
import { cn } from '@/lib/utils'

type CardProps = {
  label: string
  stack: string
  specimen: string
  selected: boolean
  onSelect: () => void
}

function FontCard({ label, stack, specimen, selected, onSelect }: CardProps) {
  return (
    <button
      type="button"
      aria-pressed={selected}
      onClick={onSelect}
      className={cn(
        'relative overflow-hidden rounded-xl border p-3 text-left transition-colors',
        selected ? 'border-primary ring-1 ring-primary' : 'border-border-hairline hover:border-border-strong',
      )}
    >
      <span
        aria-hidden="true"
        className="mb-3 block truncate text-[19px] leading-tight text-text-strong"
        style={{ fontFamily: stack }}
      >
        {specimen}
      </span>
      <span className="block truncate type-ui font-medium text-text-strong">{label}</span>
      {selected && (
        <span className="absolute right-2 top-2 flex size-5 items-center justify-center rounded-full bg-primary text-primary-foreground">
          <Check size={13} strokeWidth={3} />
        </span>
      )}
    </button>
  )
}

export function FontSettings() {
  const { sans, mono, setSans, setMono } = useFonts()

  return (
    <div className="space-y-5">
      <div>
        <p className="mb-2 type-label text-text-faint">Interface</p>
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
          {SANS_OPTIONS.map((option) => (
            <FontCard
              key={option.value}
              label={option.label}
              stack={option.stack}
              specimen="Ag 123"
              selected={sans === option.value}
              onSelect={() => setSans(option.value as SansFont)}
            />
          ))}
        </div>
      </div>
      <div>
        <p className="mb-2 type-label text-text-faint">Monospace</p>
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
          {MONO_OPTIONS.map((option) => (
            <FontCard
              key={option.value}
              label={option.label}
              stack={option.stack}
              specimen="{ }; 0x1"
              selected={mono === option.value}
              onSelect={() => setMono(option.value as MonoFont)}
            />
          ))}
        </div>
      </div>
    </div>
  )
}
