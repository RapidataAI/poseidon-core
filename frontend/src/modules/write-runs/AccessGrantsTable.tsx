import { AlertTriangle, Shield } from 'lucide-react'
import { cn } from '@/lib/utils'
import type { AccessGrant, AccessGrantView } from './types'

function severityRank(severity?: string): number {
  switch (severity) {
    case 'read':
      return 1
    case 'write':
      return 2
    default:
      // Unknown or missing severities fail loud alongside destructive grants.
      return 3
  }
}

function sortViews(views: AccessGrantView[]): AccessGrantView[] {
  return [...views].sort(
    (a, b) =>
      severityRank(b.severity) - severityRank(a.severity) ||
      a.kind.localeCompare(b.kind) ||
      a.target.localeCompare(b.target),
  )
}

function resolveViews(
  views?: AccessGrantView[] | null,
  grants?: AccessGrant[] | null,
): AccessGrantView[] {
  if (views && views.length > 0) return views
  if (grants && grants.length > 0) {
    return grants.map((g) => ({
      kind: g.kind,
      action: 'declared',
      target: JSON.stringify(g.spec) ?? '—',
      severity: 'destructive',
    }))
  }
  return []
}

function metricColumnInfo(rows: AccessGrantView[]): { header: string; mixed: boolean } | null {
  const hasValue = rows.some((r) => Boolean(r.metricValue?.trim()))
  if (!hasValue) return null
  const labels = Array.from(new Set(rows.map((r) => r.metricLabel?.trim()).filter((l): l is string => Boolean(l))))
  if (labels.length === 1) return { header: labels[0], mixed: false }
  return { header: 'Estimate', mixed: labels.length > 1 }
}

function formatMetricCell(v: AccessGrantView, mixed: boolean): string {
  const value = v.metricValue?.trim()
  if (!value) return '—'
  const label = v.metricLabel?.trim()
  if (mixed && label) return `${label}: ${value}`
  return value
}

export function AccessGrantsTable({
  views,
  grants,
  error,
}: {
  views?: AccessGrantView[] | null
  grants?: AccessGrant[] | null
  error?: boolean
}) {
  if (error) {
    return (
      <div className="mt-3 rounded-lg border border-status-failed/30 bg-status-failed/5 px-3 py-2">
        <div className="flex items-center gap-1.5 type-label text-status-failed">
          <AlertTriangle size={12} />
          Access grants unavailable
        </div>
        <p className="mt-1 type-meta text-text-body">
          Stored access grants could not be decoded. Approval is disabled.
        </p>
      </div>
    )
  }

  const rows = sortViews(resolveViews(views, grants))
  if (rows.length === 0) return null

  const metricCol = metricColumnInfo(rows)
  const footnotes = Array.from(new Set(rows.map((r) => r.footnote?.trim()).filter((f): f is string => Boolean(f))))

  return (
    <div className="mt-3 rounded-lg border border-border-hairline bg-surface-card px-3 py-2">
      <div className="flex items-center gap-1.5 type-label text-text-faint">
        <Shield size={12} />
        What this run may touch
      </div>
      <table className="mt-1 w-full border-collapse">
        <thead>
          <tr className="type-label text-text-faint">
            <th scope="col" className="w-36 text-left font-normal">Actions</th>
            <th scope="col" className="text-left font-normal">Target</th>
            {metricCol && <th scope="col" className="w-28 text-right font-normal">{metricCol.header}</th>}
          </tr>
        </thead>
        <tbody>
          {rows.map((v, idx) => (
            <tr key={`${v.kind}|${v.action}|${v.target}|${idx}`} className="border-t border-border-hairline align-baseline">
              <td className={cn('py-1 pr-2 type-ui font-medium', v.severity === 'read' ? 'text-text-body' : 'text-status-failed')}>
                {v.action || '—'}
              </td>
              <th scope="row" className="min-w-0 py-1 pr-2 text-left font-normal">
                <span className="type-meta text-text-muted">{v.kind} </span>
                <span className="break-all type-code text-text-strong">{v.target}</span>
              </th>
              {metricCol && (
                <td className="py-1 text-right type-meta text-text-body" title={v.metricTitle || undefined}>
                  {formatMetricCell(v, metricCol.mixed)}
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </table>
      {footnotes.map((note, idx) => (
        <p key={idx} className="mt-1 type-meta text-text-faint">{note}</p>
      ))}
    </div>
  )
}
