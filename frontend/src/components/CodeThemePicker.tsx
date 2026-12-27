import { Check } from 'lucide-react'
import { CODE_THEMES, useCodeTheme, type CodePalette } from '@/lib/codeTheme'
import { useTheme } from '@/lib/theme'
import { cn } from '@/lib/utils'

// The specimen is painted from the palette itself, so every card shows its theme at once.
function Specimen({ pal }: { pal?: CodePalette }) {
  const c = (slot: keyof CodePalette) => (pal ? { color: pal[slot] } : undefined)
  const cls = (slot: string) => (pal ? undefined : `hljs-${slot}`)
  return (
    <pre aria-hidden="true" className="mb-3 overflow-hidden rounded-lg border border-border-hairline bg-surface-inset px-2.5 py-2 type-code" style={c('base') ?? { color: 'var(--hl-base)' }}>
      <span style={c('comment')} className={cls('comment')}>
        {'// cap a run'}
      </span>
      {'\n'}
      <span style={c('keyword')} className={cls('keyword')}>
        func
      </span>{' '}
      <span style={c('func')} className={cls('title function_')}>
        Max
      </span>
      (n <span style={c('type')} className={cls('type')}>
        int
      </span>
      ) {'{'}
      {'\n  '}
      <span style={c('keyword')} className={cls('keyword')}>
        return
      </span>{' '}
      <span style={c('string')} className={cls('string')}>
        "ok"
      </span>
      ,{' '}
      <span style={c('number')} className={cls('number')}>
        42
      </span>
      {'\n}'}
    </pre>
  )
}

export function CodeThemeSettings() {
  const { value, set } = useCodeTheme()
  const { scheme } = useTheme()
  return (
    <div className="grid grid-cols-[repeat(auto-fill,minmax(10rem,1fr))] gap-3">
      {CODE_THEMES.map((t) => {
        const selected = value === t.value
        const pal = t.value === 'auto' ? undefined : (t[scheme] ?? undefined)
        const fallsBack = t.value !== 'auto' && !t[scheme]
        return (
          <button
            key={t.value}
            type="button"
            aria-pressed={selected}
            onClick={() => set(t.value)}
            className={cn(
              'relative overflow-hidden rounded-xl border p-3 text-left transition-colors',
              selected ? 'border-primary ring-1 ring-primary' : 'border-border-hairline hover:border-border-strong',
            )}
          >
            <Specimen pal={pal} />
            <span className="block truncate type-ui font-medium text-text-strong">{t.label}</span>
            {fallsBack && <span className="block truncate type-meta text-text-faint">Dark themes only</span>}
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
