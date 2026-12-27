import { useState } from 'react'
import { Link } from 'react-router-dom'
import { AlertTriangle, Check, ChevronDown, MessageSquare, Play, ShieldCheck, X } from 'lucide-react'
import { useUser } from '@/api/hooks'
import { Avatar } from '@/components/Avatar'
import { FileDiff } from '@/components/FileDiff'
import { runChatRouteId } from '@/lib/chat'
import { actLater, undoAction, usePendingActions, usePendingIds } from '@/lib/pendingAction'
import { isFuture, timeUntil } from '@/lib/format'
import { cn } from '@/lib/utils'
import { capabilityRendererContributions, safeCall } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import type { CapabilityRenderer } from '@/modules/types'
import { useApproveRun, useRejectRun, useRun, useRunCapabilities } from './api'
import { AccessGrantsTable } from './AccessGrantsTable'
import { CapabilityChips } from './CapabilityChips'
import { FixChanges } from './FixChanges'
import { isRunOwner } from './runs'
import type { AgentRun } from './types'

// The script stays VERBATIM and untruncated: the approval binds to a hash of these
// exact bytes, so any reformatting breaks the guarantee (docs/design/write-access.md).
// APPROVING holds an approval inside its undo window: the card reads as approved, and nothing is granted yet.
const APPROVING = 'run.approve'

export function RunApprovalCard({
  run: initial,
  showContext = false,
  fill = false,
  renderers = capabilityRendererContributions(),
}: {
  run: AgentRun
  showContext?: boolean
  // fill spans the column, as on the runs page; in a chat the card sits inset like the agent's other asks.
  fill?: boolean
  renderers?: CapabilityRenderer[]
}) {
  // The feed's copy omits the script (a list of 200 full scripts is a slow page),
  // so fetch the single-run read for the review body.
  const detail = useRun(initial.id)
  const run = detail.data ?? initial
  const caps = useRunCapabilities()
  const { data: me } = useUser()
  const approve = useApproveRun()
  const reject = useRejectRun()
  // The author or an admin decides; an admin's approval still runs with the author's credentials.
  const mine = isRunOwner(run, me?.id)
  const canDecide = mine || me?.role === 'admin'

  const [rejecting, setRejecting] = useState(false)
  const [reason, setReason] = useState('')
  const [showDryRun, setShowDryRun] = useState(false)
  const approving = usePendingIds(APPROVING).has(String(run.id))
  const busy = approve.isPending || reject.isPending || approving
  // Nobody approves bytes that are not on the screen yet.
  const approveDisabled = busy || !canDecide || run.script === undefined || Boolean(run.accessGrantsError)
  const was = run.replaces
  const approveLater = (startNow: boolean) =>
    actLater(APPROVING, [String(run.id)], `Approved run #${run.id}${startNow ? ' to start now' : ''}`, () =>
      approve.mutateAsync({
        id: run.id,
        body: startNow ? { startNow: true, sha256: run.sha256 } : { sha256: run.sha256 },
      }),
    )

  const submitReject = () => {
    if (busy) return
    reject.mutate({ id: run.id, reason: reason.trim() })
  }

  const decided = approving ? 'approved' : run.status !== 'proposed' ? run.status : undefined
  if (decided) return <DecidedRun run={run} status={decided} fill={fill} />

  return (
    <div className={cn('mx-auto w-full rounded-xl border border-status-waiting/30 bg-status-waiting/5 p-4', !fill && 'max-w-[90%] max-sm:max-w-none')}>
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <span className="flex items-center gap-2 type-ui font-medium text-status-waiting">
          <span className="size-2 animate-pulse rounded-full bg-status-waiting" />
          {was ? `Fix of run #${was.id}` : `Run #${run.id}`} needs {mine ? 'your approval' : canDecide ? 'approval, running as its author' : 'its author’s approval'}
        </span>
        <span className="type-meta text-text-faint">
          {run.lineCount} {run.lineCount === 1 ? 'line' : 'lines'}
          {run.proposalExpiresAt && (isFuture(run.proposalExpiresAt) ? ` · expires in ${timeUntil(run.proposalExpiresAt)}` : ' · expiring now')}
        </span>
        {run.slug && (
          <span className="rounded bg-surface-card px-1.5 py-0.5 type-code text-text-muted">
            {run.slug}
          </span>
        )}
        {showContext && (
          <div className="ml-auto flex items-center gap-2">
            <RunOwner run={run} />
            <Link
              to={`/chat/${encodeURIComponent(runChatRouteId(run))}`}
              className="flex items-center gap-1 rounded-lg border border-border-hairline px-2 py-1 type-meta font-medium text-text-muted hover:text-text-strong"
              title="Open the conversation this was proposed in"
            >
              <MessageSquare size={12} />
              Context
            </Link>
          </div>
        )}
      </div>

      <div className="type-body text-text-strong">{run.intent}</div>

      {run.blastRadius && (
        <div className="mt-2 rounded-lg border border-border-hairline bg-surface-card px-3 py-2">
          <div className="type-label text-text-faint">
            Blast radius
          </div>
          <div className="mt-0.5 type-body text-text-body">{run.blastRadius}</div>
        </div>
      )}

      <CapabilityChips
        capabilities={run.capabilities}
        capMeta={(name) => caps.data?.capabilities.find((c) => c.name === name)}
        renderers={renderers}
      />
      {was && <FixChanges run={run} was={was} />}
      {renderers.map((r) => {
        if (!r.Grant) return null
        const matched = run.capabilities.filter((c) => safeCall(r.id, 'capabilityRenderers.match', () => r.match(c), false))
        if (matched.length === 0) return null
        return (
          <SlotBoundary
            key={r.id}
            moduleId={r.id}
            slot="CapabilityGrant"
            resetKey={String(run.id)}
            fallback={
              <p className="mt-2 type-meta text-status-failed">
                Couldn&apos;t render {r.id} grant details for: {matched.join(', ')}
              </p>
            }
          >
            <r.Grant
              capabilities={matched}
              authorEmail={run.authorEmail}
              capMeta={(name) => caps.data?.capabilities.find((c) => c.name === name)}
              runId={run.id}
              sha256={run.sha256}
              accessGrants={run.accessGrants ?? []}
            />
          </SlotBoundary>
        )
      })}
      <AccessGrantsTable
        views={run.accessGrantViews}
        grants={run.accessGrants}
        error={run.accessGrantsError}
      />

      {/* Effects the approved hash does NOT cover: surfaced, never blocking, since only
          a human can tell a script reading agent output from one rewriting what it runs. */}
      {run.warnings && run.warnings.length > 0 && (
        <div className="mt-3 rounded-lg border border-status-failed/30 bg-status-failed/5 px-3 py-2">
          <div className="flex items-center gap-1.5 type-label text-status-failed">
            <AlertTriangle size={12} />
            Not covered by the approved hash
          </div>
          <ul className="mt-1 list-inside list-disc space-y-0.5 type-meta text-text-body">
            {run.warnings.map((w, i) => (
              <li key={i}>{w}</li>
            ))}
          </ul>
        </div>
      )}

      {run.args && run.args.length > 0 && (
        <div className="mt-3">
          <div className="type-label text-text-faint">Arguments</div>
          <pre className="mt-1 overflow-auto rounded-lg border border-border-hairline bg-surface-inset px-3 py-2 type-code text-text-strong">{run.args.map((a, i) => `$${i + 1} = ${JSON.stringify(a)}`).join('\n')}</pre>
        </div>
      )}
      {/* The bytes under review. Never truncated: the approval binds to these. A fix of bytes the reader approved
          opens on what changed, with the whole script one click away. */}
      {was?.approvedByYou && run.script !== undefined && run.script.trimEnd() !== was.script.trimEnd() ? (
        <div className="mt-3 max-h-[420px] overflow-auto rounded-lg bg-surface-card">
          <FileDiff file={{ path: `Changes since run #${was.id}`, status: 'modified', binary: false, before: was.script, after: run.script }} />
        </div>
      ) : (
        <pre className="mt-3 max-h-[420px] overflow-auto whitespace-pre-wrap break-words rounded-lg border border-border-hairline bg-surface-inset p-3 type-code text-text-strong">
          {run.script ?? (detail.isLoading ? 'Loading the script…' : '(script unavailable)')}
        </pre>
      )}
      <div className="mt-1 truncate type-code text-text-faint" title={run.sha256}>sha256 {run.sha256}</div>

      {run.dryRunOutput && (
        <div className="mt-2">
          <button
            type="button"
            onClick={() => setShowDryRun((v) => !v)}
            className="flex items-center gap-1 type-ui font-medium text-text-muted hover:text-text-strong"
          >
            <ChevronDown size={13} className={cn('transition-transform', showDryRun && 'rotate-180')} />
            Dry run
          </button>
          {showDryRun && (
            <pre className="mt-1 max-h-56 overflow-auto rounded-lg border border-border-hairline bg-surface-card p-3 type-code text-text-body">
              {run.dryRunOutput}
            </pre>
          )}
        </div>
      )}

      {rejecting ? (
        <div className="mt-4 flex flex-col gap-2">
          <input
            autoFocus
            type="text"
            value={reason}
            disabled={busy}
            onChange={(e) => setReason(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') submitReject()
              if (e.key === 'Escape') setRejecting(false)
            }}
            placeholder="Why? This is delivered into the session as the agent's next turn."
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
            {reject.isError && <span className="type-meta text-status-failed">{reject.error.message}</span>}
            <button
              type="button"
              onClick={submitReject}
              disabled={busy}
              className="ml-auto rounded-lg bg-status-failed px-4 py-2 type-ui font-medium text-white disabled:opacity-40"
            >
              Reject run
            </button>
          </div>
        </div>
      ) : (
        <div className="mt-4 flex flex-wrap items-center gap-2">
          {canDecide && (
            <button
              type="button"
              onClick={() => setRejecting(true)}
              disabled={busy}
              aria-label="Reject"
              className="flex items-center gap-1.5 rounded-lg px-2.5 py-2 type-ui font-medium text-text-muted hover:bg-surface-hover hover:text-text-strong disabled:opacity-40"
            >
              <X size={14} strokeWidth={2.5} />
              <span className="max-sm:hidden">Reject</span>
            </button>
          )}
          <div className="ml-auto flex items-center gap-2 max-sm:min-w-0 max-sm:flex-1 max-sm:[&>button]:flex-1 max-sm:[&>button]:justify-center max-sm:[&>button]:px-2 [&>button]:whitespace-nowrap">
            {(approve.isError || reject.isError) && (
              <span className="type-meta text-status-failed">
                {(approve.error as Error | null)?.message ??
                  (reject.error as Error | null)?.message ??
                  'Something went wrong — try again.'}
              </span>
            )}
            {/* Approve creates the grant but runs nothing; the session triggers it. Keep
                it distinct from "Approve & run" so a reviewer can approve without starting. */}
            <button
              type="button"
              onClick={() => !approveDisabled && approveLater(false)}
              disabled={approveDisabled}
              className="flex items-center gap-1.5 rounded-lg border border-border-strong px-3 py-2 type-ui font-medium text-text-strong hover:bg-surface-hover disabled:opacity-40"
            >
              <ShieldCheck size={14} />
              Approve
            </button>
            <button
              type="button"
              onClick={() => !approveDisabled && approveLater(true)}
              disabled={approveDisabled}
              className="flex items-center gap-1.5 rounded-lg bg-primary px-4 py-2 type-ui font-medium text-primary-foreground disabled:opacity-40"
            >
              <Play size={14} />
              Approve & run
            </button>
          </div>
        </div>
      )}
    </div>
  )
}

const DECIDED: Partial<Record<AgentRun['status'], string>> = { approved: 'Approved', running: 'Approved, running', rejected: 'Rejected', expired: 'Expired' }

// DecidedRun is the card once a decision is made, drawn at the click: Undo while the window is open.
function DecidedRun({ run, status, fill }: { run: AgentRun; status: AgentRun['status']; fill: boolean }) {
  const open = usePendingActions().actions.some((a) => a.kind === APPROVING && a.ids.has(String(run.id)))
  const declined = status === 'rejected' || status === 'expired'
  return (
    <div
      className={cn(
        'mx-auto flex w-full items-center gap-2 rounded-xl border px-4 py-2.5 type-ui',
        declined ? 'border-border-hairline bg-surface-card text-text-muted' : 'border-status-done/30 bg-status-done/5 text-status-done',
        !fill && 'max-w-[90%] max-sm:max-w-none',
      )}
    >
      {declined ? <X size={14} /> : <Check size={14} />}
      <span className="min-w-0 flex-1 truncate font-medium">
        {DECIDED[status] ?? status} run #{run.id}
        {run.slug && <span className="font-normal text-text-muted"> · {run.slug}</span>}
      </span>
      {open && (
        <button type="button" onClick={() => undoAction({ id: String(run.id) })} className="rounded-lg px-2 py-1 font-medium text-text-strong hover:bg-surface-hover">
          Undo
        </button>
      )}
    </div>
  )
}

// The owner of the proposing session, the only person who may approve it.
export function RunOwner({
  run,
  sizePx = 18,
  className,
}: {
  run: AgentRun
  sizePx?: number
  className?: string
}) {
  const label = run.authorName || run.authorEmail
  if (!label) return null
  return (
    <span className={cn('flex min-w-0 flex-none items-center gap-1.5 type-meta text-text-muted', className)}>
      <Avatar name={run.authorName} email={run.authorEmail} sizePx={sizePx} title={run.authorEmail} />
      <span className="truncate">{label}</span>
    </span>
  )
}
