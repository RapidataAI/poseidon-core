import { useSearchParams } from 'react-router-dom'
import { useKeyCommand } from '@/lib/keymap'
import { cn } from '@/lib/utils'
import { useVariantFlags, type VariantFlag } from '@/lib/variants'

// VariantSwitcher floats over a page that reads design variants: one row per flag, 0 for the page as
// shipped, 1–9 for its options. The keys drive the first flag.
export function VariantSwitcher() {
  const flags = useVariantFlags()
  const [params, setParams] = useSearchParams()

  function pick(flag: VariantFlag, id: string | null) {
    const p = new URLSearchParams(params)
    if (id === null) p.delete(flag.key)
    else p.set(flag.key, id)
    setParams(p, { replace: true })
  }

  useKeyCommand(
    'variant.pick',
    (n) => {
      const first = flags[0]
      if (typeof n !== 'number' || !first || n > first.options.length) return false
      pick(first, n === 0 ? null : first.options[n - 1].id)
    },
    flags.length > 0,
  )

  if (flags.length === 0) return null
  return (
    <div
      data-part="variant-switcher"
      className="fixed bottom-4 left-1/2 z-50 flex w-max max-w-[calc(100vw-2rem)] -translate-x-1/2 flex-col gap-1 rounded-2xl border border-border-hairline bg-surface-panel p-1.5 shadow-2xl"
    >
      {flags.map((flag, i) => {
        const current = params.get(flag.key)
        const choices = [{ id: null, label: 'As shipped' }, ...flag.options]
        return (
          <div key={flag.key} className="flex flex-wrap items-center gap-1">
            <span className="px-2 type-label text-text-faint">{flag.key}</span>
            {choices.map((o, n) => {
              const on = o.id === null ? !flag.options.some((x) => x.id === current) : o.id === current
              return (
                <button
                  key={o.id ?? ''}
                  onClick={() => pick(flag, o.id)}
                  className={cn(
                    'flex items-center gap-1.5 rounded-xl px-3 py-1.5 type-ui',
                    on ? 'bg-primary font-medium text-white' : 'text-text-muted hover:bg-surface-hover',
                  )}
                >
                  {i === 0 && n < 10 && <kbd className={cn('type-meta', on ? 'text-white/70' : 'text-text-faint')}>{n}</kbd>}
                  {o.label}
                </button>
              )
            })}
          </div>
        )
      })}
    </div>
  )
}
