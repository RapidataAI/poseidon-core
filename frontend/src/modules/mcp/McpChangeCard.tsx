import { useState } from 'react'
import { ShieldCheck, X } from 'lucide-react'
import { useUser } from '@/api/hooks'
import { timeUntil } from '@/lib/format'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import { cn } from '@/lib/utils'
import { useApproveMcpChange, useMcpChange, useRejectMcpChange } from './api'
import type { McpChangeCall, McpChangeSet, McpPublishes } from './types'

// McpChangeCard is the account owner's review of held MCP writes. Arguments are never truncated, and
// Raw shows the exact bytes the approval's sha256 binds; only the owner gets calls and buttons.
// APPROVING holds an approval inside its undo window: nothing is applied yet.
const APPROVING = 'mcp.approve'

export function McpChangeCard({ change: initial }: { change: McpChangeSet }) {
  const detail = useMcpChange(initial.id)
  const change = detail.data ?? initial
  const { data: me } = useUser()
  const approve = useApproveMcpChange()
  const reject = useRejectMcpChange()
  const mine = !!me?.id && me.id === change.ownerId
  const [rejecting, setRejecting] = useState(false)
  const [reason, setReason] = useState('')
  const approving = usePendingIds(APPROVING).has(String(change.id))
  const busy = approve.isPending || reject.isPending || approving
  const decided = approve.data ?? reject.data ?? (change.state === 'pending' ? undefined : change)
  const proposer = change.proposedBy
  const error = (approve.error as Error | null)?.message ?? (reject.error as Error | null)?.message

  return (
    <div className="mx-auto w-full max-w-[90%] rounded-xl border border-status-waiting/30 bg-status-waiting/5 p-4">
      <div className="mb-2 flex flex-wrap items-center gap-2">
        <span className="flex items-center gap-2 type-meta font-medium text-status-waiting">
          {!decided && <span className="size-2 animate-pulse rounded-full bg-status-waiting" />}
          {change.serverTitle} change set #{change.id}{' '}
          {decided ? '' : mine ? 'needs your approval' : `is waiting on ${change.ownerEmail}`}
        </span>
        <span className="type-meta text-text-faint">
          {change.callCount} {change.callCount === 1 ? 'call' : 'calls'}
          {!decided && ` · expires ${timeUntil(change.expiresAt)}`}
        </span>
      </div>

      {proposer && (
        <div data-testid="mcp-proposer" className="mb-1 type-ui font-medium text-text-strong">
          Proposed by {proposer}, to run on {mine ? 'your' : `${change.ownerEmail}'s`} {change.serverTitle} account
        </div>
      )}
      <div className="type-body text-text-strong">
        {proposer && change.summary && <span className="text-text-muted">Note from their session: </span>}
        {change.summary || <span className="text-text-muted">The session has not summarised this change yet.</span>}
      </div>

      {mine && change.publishes && <PublishesNotice publishes={change.publishes} />}

      {mine && (
        <div className="mt-3 flex flex-col gap-2">
          {detail.isLoading && <div className="type-meta text-text-muted">Loading the calls…</div>}
          {(decided?.calls ?? change.calls ?? []).map((c) => (
            <CallView key={c.seq} call={c} />
          ))}
          {change.sha256 && <div className="type-code text-text-faint">sha256 {change.sha256}</div>}
        </div>
      )}

      {decided ? (
        <div
          className={cn(
            'mt-3 type-body font-medium',
            decided.state === 'executed' && 'text-status-done',
            (decided.state === 'failed' || decided.state === 'rejected') && 'text-status-failed',
            (decided.state === 'expired' || decided.state === 'withdrawn' || decided.state === 'approved') && 'text-text-muted',
          )}
        >
          {decided.state === 'executed' && 'Applied.'}
          {decided.state === 'failed' && (proposer ? (mine ? 'Failed — the results are above.' : `Failed — ask ${change.ownerEmail} for details.`) : 'Failed — the session has the details.')}
          {decided.state === 'rejected' && 'Rejected. Nothing was changed.'}
          {decided.state === 'expired' && 'Expired. Nothing was changed.'}
          {decided.state === 'withdrawn' && 'Withdrawn by the session. Nothing was changed.'}
          {decided.state === 'approved' && 'Applying…'}
        </div>
      ) : (
        mine &&
        (rejecting ? (
          <div className="mt-4 flex flex-col gap-2">
            <input
              autoFocus
              type="text"
              value={reason}
              disabled={busy}
              onChange={(e) => setReason(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !busy) reject.mutate({ id: change.id, reason: reason.trim() })
                if (e.key === 'Escape') setRejecting(false)
              }}
              placeholder={
                proposer
                  ? `Why? This is delivered into ${proposer}'s session as its next turn.`
                  : 'Why? This is delivered into the session as its next turn.'
              }
              className="rounded-lg border border-border-hairline bg-surface-card px-3 py-2 type-body text-text-strong placeholder:text-text-faint focus:border-border-focus focus:outline-none disabled:opacity-50"
            />
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => setRejecting(false)}
                disabled={busy}
                className="rounded-lg px-2.5 py-2 type-ui font-medium text-text-muted hover:bg-surface-hover disabled:opacity-40"
              >
                Cancel
              </button>
              <button
                type="button"
                onClick={() => !busy && reject.mutate({ id: change.id, reason: reason.trim() })}
                disabled={busy}
                className="ml-auto rounded-lg bg-status-failed px-4 py-2 type-ui font-medium text-white disabled:opacity-40"
              >
                {reject.isPending ? 'Rejecting…' : 'Reject change set'}
              </button>
            </div>
          </div>
        ) : (
          <div className="mt-4 flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={() => setRejecting(true)}
              disabled={busy}
              className="flex items-center gap-1.5 rounded-lg px-2.5 py-2 type-ui font-medium text-text-muted hover:bg-surface-hover hover:text-text-strong disabled:opacity-40"
            >
              <X size={14} strokeWidth={2.5} />
              Reject
            </button>
            <div className="ml-auto flex items-center gap-2">
              {error && <span className="type-meta text-status-failed">{error}</span>}
              <button
                type="button"
                onClick={() => {
                  const sha256 = change.sha256
                  if (busy || !sha256) return
                  actLater(APPROVING, [String(change.id)], `Approved ${change.serverTitle} change set #${change.id}`, () => approve.mutateAsync({ id: change.id, sha256 }))
                }}
                disabled={busy || !change.sha256}
                className="flex items-center gap-1.5 rounded-lg bg-primary px-4 py-2 type-ui font-medium text-primary-foreground disabled:opacity-40"
              >
                <ShieldCheck size={14} />
                {approving || approve.isPending ? 'Applying…' : 'Approve & apply'}
              </button>
            </div>
          </div>
        ))
      )}
    </div>
  )
}

function fileName(src: string): string {
  try {
    return decodeURIComponent(new URL(src, window.location.origin).pathname.split('/').pop() || src)
  } catch {
    return src
  }
}

// PublishesNotice is the gateway's account of what approving makes public; never the agent's words.
export function PublishesNotice({ publishes }: { publishes: McpPublishes }) {
  const images = publishes.images ?? []
  const files = publishes.files ?? []
  return (
    <div data-testid="mcp-publishes" className="mt-3 rounded-lg border border-status-waiting/40 bg-surface-card p-3">
      {images.length > 0 && (
        <div className="type-ui font-medium text-text-strong">
          Publishes {images.length} {images.length === 1 ? 'image' : 'images'} on {publishes.host} for ≤{publishes.minutes} min
        </div>
      )}
      {files.length > 0 && (
        <div className="type-ui font-medium text-text-strong">
          Uploads {files.length} {files.length === 1 ? 'file' : 'files'} from your dump; nothing is made public
          <ul className="mt-1 type-meta">
            {files.map((src) => (
              <li key={src}>
                <a href={src} target="_blank" rel="noreferrer" className="break-all underline">
                  {fileName(src)}
                </a>
              </li>
            ))}
          </ul>
        </div>
      )}
      {publishes.error && <div className="mt-1 type-meta text-status-failed">Approving will fail before anything is sent: {publishes.error}</div>}
      {images.length > 0 && (
        <div className="mt-2 flex flex-wrap gap-2">
          {images.map((src) => (
            <a key={src} href={src} target="_blank" rel="noreferrer" className="block">
              <img
                src={src}
                alt="Image to publish"
                referrerPolicy="no-referrer"
                className="h-20 max-w-[160px] rounded border border-border-hairline bg-surface-inset object-contain"
              />
            </a>
          ))}
        </div>
      )}
    </div>
  )
}

// CallView shows one call's arguments pretty-printed, or the verbatim bytes on demand.
export function CallView({ call }: { call: McpChangeCall }) {
  const [raw, setRaw] = useState(false)
  let pretty: string | undefined
  try {
    pretty = JSON.stringify(JSON.parse(call.arguments || '{}'), null, 2)
  } catch {
    pretty = undefined
  }
  const showRaw = raw || pretty === undefined
  return (
    <div className="rounded-lg border border-border-hairline bg-surface-card p-3">
      <div className="flex items-center gap-2">
        <span className="type-ui font-semibold text-text-strong">
          {call.seq}. {call.toolTitle || call.tool}
        </span>
        <span className="type-code text-text-faint">{call.tool}</span>
        {pretty !== undefined && (
          <button
            type="button"
            onClick={() => setRaw((v) => !v)}
            className="ml-auto type-meta font-medium text-text-muted hover:text-text-strong"
          >
            {raw ? 'Formatted' : 'Raw'}
          </button>
        )}
      </div>
      <pre
        data-testid={`mcp-call-${call.seq}`}
        className="mt-2 max-h-[420px] overflow-auto whitespace-pre-wrap break-all rounded border border-border-hairline bg-surface-inset p-2 type-code text-text-strong"
      >
        {showRaw ? call.arguments : pretty}
      </pre>
      {call.executed && (
        <div className={cn('mt-2 whitespace-pre-wrap type-meta', call.isError ? 'text-status-failed' : 'text-text-body')}>
          {call.result}
        </div>
      )}
    </div>
  )
}
