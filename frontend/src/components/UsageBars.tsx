import { cn } from '@/lib/utils'
import { timeAgo, timeUntil } from '@/lib/format'

export interface UsageWindow {
  label: string
  usedPercent: number
  resetsAt?: string
}

// UsageBars draws a subscription's rate-limit windows, one bar each, and how old the reading is.
export function UsageBars({ windows, observedAt }: { windows: UsageWindow[]; observedAt?: string }) {
  if (windows.length === 0) return null
  return (
    <div className="flex flex-col gap-1" aria-label="Subscription usage">
      {windows.map((w) => (
        <UsageBar key={w.label} window={w} />
      ))}
      {observedAt && <p className="type-meta text-text-faint">{seenLabel(observedAt)}</p>}
    </div>
  )
}

function seenLabel(iso: string): string {
  const ago = timeAgo(iso)
  return ago === 'just now' ? 'seen just now' : `seen ${ago} ago`
}

function UsageBar({ window: w }: { window: UsageWindow }) {
  const pct = Math.min(100, Math.max(0, Math.round(w.usedPercent)))
  const reset = timeUntil(w.resetsAt)
  return (
    <div className="flex items-center gap-2">
      <span className="w-10 shrink-0 type-meta text-text-muted">{w.label}</span>
      <div
        role="progressbar"
        aria-label={`${w.label} usage`}
        aria-valuenow={pct}
        aria-valuemin={0}
        aria-valuemax={100}
        className="h-1.5 min-w-0 flex-1 overflow-hidden rounded-full bg-surface-inset"
      >
        <div
          className={cn('h-full rounded-full', pct >= 90 ? 'bg-status-failed' : pct >= 70 ? 'bg-status-pending' : 'bg-status-done')}
          style={{ width: `${pct}%` }}
        />
      </div>
      <span className="w-36 shrink-0 text-right type-meta text-text-muted">
        {pct}%{reset && reset !== 'now' && ` · resets in ${reset}`}
      </span>
    </div>
  )
}
