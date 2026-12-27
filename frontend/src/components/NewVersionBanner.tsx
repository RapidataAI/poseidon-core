import { RefreshCw } from 'lucide-react'
import { useBuildSnooze, useLatestBuild } from '@/lib/staleBuild'

// NewVersionBanner asks the reader to refresh once a new dashboard build is deployed; it never reloads
// on its own, so a draft or a scroll position survives. Snoozing hides it for an hour, never for good.
export function NewVersionBanner() {
  const latest = useLatestBuild()
  const [snoozed, snooze] = useBuildSnooze(latest)
  if (!latest || snoozed) return null
  return (
    <div className="pointer-events-none fixed inset-x-2 top-2 z-50 flex justify-center">
      <div
        role="status"
        className="pointer-events-auto flex max-w-full items-center gap-2.5 rounded-xl border border-border-hairline bg-surface-panel py-1.5 pl-3 pr-1.5 text-text-body shadow-2xl"
      >
        <RefreshCw size={14} className="flex-none text-primary" />
        <span className="min-w-0 type-ui">A new version of Poseidon is available.</span>
        <button
          type="button"
          onClick={() => window.location.reload()}
          className="flex-none rounded-md px-2 py-1 type-ui font-semibold text-primary hover:bg-surface-hover"
        >
          Refresh
        </button>
        <button
          type="button"
          onClick={snooze}
          className="flex-none rounded-md px-2 py-1 type-ui text-text-muted hover:bg-surface-hover hover:text-text-strong"
        >
          Snooze 1h
        </button>
      </div>
    </div>
  )
}
