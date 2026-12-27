import { useState } from 'react'
import { Check, X } from 'lucide-react'
import type { PackRevision } from '@/api/types'
import { useDecidePackProposal } from '@/api/hooks'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import { cn } from '@/lib/utils'

// APPROVING holds an approval inside its undo window: nothing is published yet.
const APPROVING = 'pack.approve'

// PackProposalDecision is an agent's pack proposal as its person settles it: Approve publishes it,
// Reject drops it; once decided it says how. Someone who may not decide it sees that it waits for an admin.
export function PackProposalDecision({ revision, canDecide }: { revision: PackRevision; canDecide?: boolean }) {
  const decide = useDecidePackProposal()
  const [rejecting, setRejecting] = useState(false)
  const [reason, setReason] = useState('')
  const id = `${revision.pack}@${revision.rev}`
  const approving = usePendingIds(APPROVING).has(id)
  const state = decide.data?.state ?? revision.state
  const busy = decide.isPending || approving
  if (state !== 'proposed') return <DecidedLine revision={decide.data ?? revision} />
  if (canDecide === false)
    return <p className="mt-2 type-meta font-medium text-text-muted">Waiting for an admin's approval; the agent tells you the decision.</p>
  const send = (approve: boolean) => decide.mutate({ pack: revision.pack, rev: revision.rev, approve, reason: reason.trim() })
  return (
    <div className="mt-2 flex flex-wrap items-center gap-2">
      {rejecting ? (
        <>
          <input
            autoFocus
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && !busy && send(false)}
            placeholder="Why not? (optional, the agent reads it)"
            className="min-w-0 flex-1 rounded-md border border-border-hairline bg-surface px-2 py-1 type-ui"
          />
          <button type="button" disabled={busy} onClick={() => send(false)} className="rounded-md px-2.5 py-1 type-ui font-medium text-status-failed hover:bg-surface-hover disabled:opacity-40">
            {decide.isPending ? 'Rejecting…' : 'Reject'}
          </button>
          <button type="button" onClick={() => setRejecting(false)} className="rounded-md px-2.5 py-1 type-ui text-text-muted hover:bg-surface-hover">
            Cancel
          </button>
        </>
      ) : (
        <>
          <button
            type="button"
            disabled={busy}
            onClick={() => actLater(APPROVING, [id], `Approved ${revision.pack} proposal ${revision.rev}`, () => decide.mutateAsync({ pack: revision.pack, rev: revision.rev, approve: true }))}
            className="flex items-center gap-1.5 rounded-md bg-primary px-3 py-1 type-ui font-medium text-primary-foreground disabled:opacity-40"
          >
            <Check size={13} />
            {busy ? 'Publishing…' : 'Approve'}
          </button>
          <button type="button" disabled={busy} onClick={() => setRejecting(true)} className="flex items-center gap-1 rounded-md px-2.5 py-1 type-ui text-text-muted hover:bg-surface-hover disabled:opacity-40">
            <X size={13} />
            Reject
          </button>
        </>
      )}
      {decide.error && <span className="type-meta text-status-failed">{(decide.error as Error).message}</span>}
    </div>
  )
}

function DecidedLine({ revision }: { revision: PackRevision }) {
  const by = revision.decidedBy ? ` by ${revision.decidedBy}` : ''
  const text: Record<string, string> = {
    approved: `Approved${by}: live as r${revision.appliedRev ?? '?'}.`,
    rejected: `Rejected${by}. Nothing changed.`,
    outdated: 'Outdated: the pack changed the same files since. The agent was asked to propose again.',
    withdrawn: 'Withdrawn by the agent.',
    live: 'Live.',
  }
  return (
    <p className={cn('mt-2 type-meta font-medium', revision.state === 'approved' || revision.state === 'live' ? 'text-status-done' : 'text-text-muted')}>
      {text[revision.state] ?? revision.state}
    </p>
  )
}
