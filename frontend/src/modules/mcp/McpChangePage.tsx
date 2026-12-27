import { Link, useParams } from 'react-router-dom'
import { ApiError } from '@/api/client'
import { useMcpChange } from './api'
import { McpChangeCard } from './McpChangeCard'

// McpChangePage is a change set on its own, for a teammate's proposal: its owner reviews it here,
// never in the proposer's chat.
export function McpChangePage() {
  const { changeId } = useParams()
  const id = Number(changeId)
  const { data, error, isLoading } = useMcpChange(Number.isInteger(id) && id > 0 ? id : undefined)
  return (
    <div className="mx-auto flex w-full max-w-3xl flex-col gap-4 p-4 sm:p-6">
      <Link to="/inbox" className="type-meta text-text-muted hover:text-text-strong">
        ← For you
      </Link>
      {isLoading && <p className="type-body text-text-muted">Loading the change set…</p>}
      {(error || (!isLoading && !data)) && (
        <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">
          {error instanceof ApiError && error.status === 404 ? 'No such change set.' : 'Could not load the change set.'}
        </p>
      )}
      {data && <McpChangeCard change={data} />}
    </div>
  )
}
