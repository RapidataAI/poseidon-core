import type { MessageAction } from '@/api/types'
import { useMcpChange } from './api'
import { CallView } from './McpChangeCard'

// ChangeSetCalls shows a decided set's calls and results; the gateway returns them to the account owner only.
export function ChangeSetCalls({ action }: { action: MessageAction }) {
  const { data, error, isLoading } = useMcpChange(Number(action.ref) || undefined)
  if (isLoading) return <p className="mt-2 type-meta text-text-muted">Loading calls…</p>
  if (error || !data) return <p className="mt-2 type-meta text-status-failed">Could not load this change set.</p>
  if (!data.calls?.length) return <p className="mt-2 type-meta text-text-muted">Only {data.ownerEmail} can see these calls.</p>
  return (
    <div className="mt-2 flex max-w-full flex-col gap-2">
      {data.summary && <p className="type-body text-text-body">{data.summary}</p>}
      {data.calls.map((c) => (
        <CallView key={c.seq} call={c} />
      ))}
    </div>
  )
}
