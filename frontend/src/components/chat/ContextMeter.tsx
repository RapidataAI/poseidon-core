import { Minimize2 } from 'lucide-react'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { formatTokens } from '@/lib/format'

function fillColor(pct: number): string {
  if (pct >= 85) return 'var(--status-failed)'
  if (pct >= 60) return 'var(--status-pending)'
  return 'var(--text-faint)'
}

function Ring({ pct, size = 16, stroke = 2.5 }: { pct: number; size?: number; stroke?: number }) {
  const r = (size - stroke) / 2
  const c = 2 * Math.PI * r
  return (
    <svg width={size} height={size} viewBox={`0 0 ${size} ${size}`} className="flex-none -rotate-90" aria-hidden>
      <circle cx={size / 2} cy={size / 2} r={r} fill="none" stroke="var(--border-hairline)" strokeWidth={stroke} />
      <circle
        cx={size / 2}
        cy={size / 2}
        r={r}
        fill="none"
        stroke={fillColor(pct)}
        strokeWidth={stroke}
        strokeDasharray={c}
        strokeDashoffset={c * (1 - Math.min(pct, 100) / 100)}
        strokeLinecap="round"
      />
    </svg>
  )
}

// ContextMeter is how full the chat's context window was on its latest turn, beside the composer.
export function ContextMeter({
  tokens,
  window,
  baseline,
  onCompact,
  compactState,
}: {
  tokens: number
  window: number
  // The fill the chat started from (chatstore.ContextBaseline); without it there is no split.
  baseline?: number
  onCompact?: () => void
  compactState?: 'pending' | 'queued'
}) {
  const pct = Math.min(100, Math.round((tokens / window) * 100))
  const color = fillColor(pct)
  const fill = pct >= 60 ? color : 'var(--accent-live)'
  const split = baseline !== undefined && baseline > 0 && baseline <= tokens
  const rows = split
    ? [
        { label: 'Start of chat', hint: 'system, tools, rules, first message', v: baseline, color: 'var(--text-faint)' },
        { label: 'Conversation', v: tokens - baseline, color: fill },
      ]
    : []
  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          type="button"
          aria-label="Context"
          title={`Context ${pct}% full`}
          className="flex items-center gap-1.5 rounded-lg px-2 py-1 type-meta text-text-muted transition-colors hover:bg-surface-hover hover:text-text-strong"
        >
          <Ring pct={pct} />
          <span style={pct >= 60 ? { color } : undefined}>{pct}%</span>
        </button>
      </PopoverTrigger>
      <PopoverContent align="end" side="top" className="w-64 border-border-hairline bg-surface-panel p-3 type-ui text-text-body">
        <div className="flex items-baseline justify-between gap-3">
          <span className="font-semibold text-text-strong">Context {pct}% full</span>
          <span className="type-meta text-text-muted">
            {formatTokens(tokens)} / {formatTokens(window)}
          </span>
        </div>
        <div className="my-2 flex h-1.5 overflow-hidden rounded-full bg-surface-inset">
          {split ? (
            rows.map((r) => <div key={r.label} className="h-full" style={{ width: `${(r.v / window) * 100}%`, background: r.color }} />)
          ) : (
            <div className="h-full rounded-full" style={{ width: `${pct}%`, background: fill }} />
          )}
        </div>
        {split && (
          <dl className="mb-2 space-y-1">
            {rows.map((r) => (
              <div key={r.label} className="flex items-baseline justify-between gap-3">
                <dt className="flex min-w-0 items-baseline gap-1.5">
                  <span className="size-2 flex-none translate-y-px rounded-sm" style={{ background: r.color }} />
                  <span className="min-w-0">
                    <span className="block whitespace-nowrap text-text-strong">{r.label}</span>
                    {r.hint && <span className="block type-meta text-text-faint">{r.hint}</span>}
                  </span>
                </dt>
                <dd className="flex-none type-meta text-text-muted">{formatTokens(r.v)}</dd>
              </div>
            ))}
            <div className="flex items-baseline justify-between gap-3">
              <dt className="flex items-baseline gap-1.5">
                <span className="size-2 flex-none translate-y-px rounded-sm bg-surface-inset ring-1 ring-border-hairline" />
                <span className="text-text-strong">Free</span>
              </dt>
              <dd className="type-meta text-text-muted">{formatTokens(window - tokens)}</dd>
            </div>
          </dl>
        )}
        <p className="text-text-muted">
          {pct >= 85
            ? 'Nearly full. The agent compacts on its own soon, which summarises older turns.'
            : 'What the agent sent the model on its latest turn.'}
        </p>
        {onCompact && (
          <button
            type="button"
            onClick={onCompact}
            disabled={!!compactState}
            className="mt-2.5 inline-flex items-center gap-1.5 rounded-lg border border-border-hairline px-2.5 py-1 font-medium text-text-strong hover:bg-surface-hover disabled:opacity-60"
          >
            <Minimize2 size={12} /> {compactState === 'queued' ? 'Compact queued' : 'Compact now'}
          </button>
        )}
      </PopoverContent>
    </Popover>
  )
}
