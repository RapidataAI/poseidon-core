import { useMemo, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { ChevronDown, ChevronRight, MessageSquare, Play, ShieldCheck, Terminal, X } from 'lucide-react'
import { useUser } from '@/api/hooks'
import { isFuture, timeAgo, timeUntil } from '@/lib/format'
import { runChatRouteId } from '@/lib/chat'
import { AccountSheet } from '@/components/AccountSheet'
import { cn } from '@/lib/utils'
import { CapabilityChips } from './CapabilityChips'
import { useRun, useRunCapabilities, useRunLog, useRuns, useStartRun } from './api'
import { RunApprovalCard, RunOwner } from './RunApprovalCard'
import { isRunOwner } from './runs'
import type { AgentRun, AgentRunStatus, RunCapability } from './types'

// The write-run audit feed (docs/design/write-access.md), team-wide so anyone can check every write
// had an approved grant; it also lists capabilities defined but not provisioned here.
export function RunsPage() {
  const { data: runs = [], isLoading } = useRuns()
  const { data: caps } = useRunCapabilities()
  const { data: me } = useUser()
  const [params] = useSearchParams()
  const [expanded, setExpanded] = useState<number | null>(() => Number(params.get('run')) || null)
  const [mineOnly, setMineOnly] = useState(false)

  // The pending set splits by OWNER: a run's author or an admin decides it, so the viewer's own come
  // first and teammates' stay one click away.
  const { mine, theirs, feed } = useMemo(() => {
    const owned = (r: AgentRun) => isRunOwner(r, me?.id)
    const pending = runs.filter((r) => r.status === 'proposed')
    return {
      mine: pending.filter(owned),
      theirs: pending.filter((r) => !owned(r)),
      feed: mineOnly ? runs.filter(owned) : runs,
    }
  }, [runs, me?.id, mineOnly])

  return (
    <div className="flex h-full flex-col">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 pb-1.5 pt-4 md:px-6">
        <h1 className="type-title text-text-strong">Write runs</h1>
        <span className="type-meta text-text-faint max-sm:hidden">
          {runs.length} run{runs.length === 1 ? '' : 's'}
        </span>
        {mine.length > 0 && (
          <span className="rounded-full border border-status-waiting/30 bg-status-waiting/10 px-2 py-0.5 type-meta font-medium text-status-waiting">
            {mine.length} waiting on you
          </span>
        )}
        {theirs.length > 0 && (
          <span className="rounded-full border border-border-hairline px-2 py-0.5 type-meta font-medium text-text-muted">
            {theirs.length} on the team
          </span>
        )}
        <span className="hidden type-meta text-text-faint sm:inline">
          Scripts a session proposed, and what a human decided.
        </span>
        <AccountSheet className="ml-auto flex-none rounded-full md:hidden" />
      </div>

      <div className="scroll min-h-0 flex-1 overflow-y-auto px-4 pb-6 pt-2 md:px-6">
        <div className="mx-auto flex max-w-3xl flex-col gap-4">
          {caps && <CapabilityStrip capabilities={caps.capabilities} />}

          {/* Proposals first: they are the only rows that need someone. */}
          {mine.length > 0 && (
            <div className="flex flex-col gap-3">
              <h2 className="px-1 type-label text-text-faint">
                Awaiting your review
              </h2>
              {mine.map((run) => (
                <RunApprovalCard key={run.id} run={run} showContext fill />
              ))}
            </div>
          )}

          {theirs.length > 0 && <TeamProposals runs={theirs} defaultOpen={mine.length === 0} />}

          <div className="flex flex-col gap-2">
            <div className="flex items-center gap-2 px-1">
              <h2 className="type-label text-text-faint">
                Audit feed
              </h2>
              <button
                type="button"
                onClick={() => setMineOnly((v) => !v)}
                className={cn(
                  'ml-auto rounded-lg border px-2 py-0.5 type-ui font-medium transition-colors',
                  mineOnly
                    ? 'border-primary/50 bg-primary/10 text-primary'
                    : 'border-border-hairline text-text-muted hover:text-text-strong',
                )}
              >
                Mine
              </button>
            </div>
            {isLoading ? (
              <p className="px-1 py-10 text-center type-body text-text-faint">Loading runs…</p>
            ) : runs.length === 0 ? (
              <p className="px-1 py-10 text-center type-body text-text-faint">
                No runs yet. A session proposes one when an ops task ends in a script instead of a PR.
              </p>
            ) : feed.length === 0 ? (
              <p className="px-1 py-10 text-center type-body text-text-faint">
                None of these runs are yours.
              </p>
            ) : (
              feed.map((run) => (
                <RunRow
                  key={run.id}
                  run={run}
                  expanded={expanded === run.id}
                  onToggle={() => setExpanded(expanded === run.id ? null : run.id)}
                />
              ))
            )}
          </div>
        </div>
      </div>
    </div>
  )
}

// TeamProposals holds the proposals someone else owns, which the reader may read or reject but
// not approve. Collapsed while the reader has reviews of their own, open otherwise.
function TeamProposals({ runs, defaultOpen }: { runs: AgentRun[]; defaultOpen: boolean }) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <div className="flex flex-col gap-3">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex items-center gap-1.5 px-1 type-label text-text-faint hover:text-text-muted"
      >
        <ChevronDown size={13} className={cn('transition-transform', open && 'rotate-180')} />
        {runs.length} awaiting a teammate
      </button>
      {open && runs.map((run) => <RunApprovalCard key={run.id} run={run} showContext fill />)}
    </div>
  )
}

// CapabilityStrip shows what this deployment can grant. Unavailable capabilities
// are listed dimmed rather than hidden — that is the difference between "not
// wired up yet" and "does not exist", and the reader needs to know which.
function CapabilityStrip({ capabilities }: { capabilities: RunCapability[] }) {
  const [open, setOpen] = useState(false)
  const live = capabilities.filter((c) => c.available)
  return (
    <div className="rounded-lg border border-border-hairline bg-surface-card px-3 py-2">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center gap-2 text-left type-ui text-text-muted hover:text-text-strong"
      >
        <ChevronDown size={13} className={cn('transition-transform', open && 'rotate-180')} />
        <span className="font-medium">
          {live.length} of {capabilities.length} capabilities provisioned here
        </span>
        <span className="ml-auto flex flex-wrap gap-1">
          {live.map((c) => (
            <span
              key={c.name}
              className="rounded-full border border-border-hairline px-1.5 py-0.5 type-code leading-none text-text-muted"
            >
              {c.name}
            </span>
          ))}
        </span>
      </button>
      {open && (
        <ul className="mt-2 flex flex-col gap-1.5 border-t border-border-hairline pt-2">
          {capabilities.map((c) => (
            <li key={c.name} className="flex flex-wrap items-baseline gap-x-2 type-ui">
              <span
                className={cn(
                  'type-code',
                  c.available ? 'text-text-strong' : 'text-text-faint line-through',
                )}
              >
                {c.name}
                {c.scopeNeeded && '->scope'}
              </span>
              <span className="rounded bg-surface-inset px-1 py-0.5 type-meta text-text-faint">
                phase {c.phase}
              </span>
              <span className="text-text-muted">{c.summary}</span>
              {c.neverDoes && (
                <span className="text-text-faint">· never: {c.neverDoes}</span>
              )}
              {!c.available && c.unavailable && (
                <span className="w-full type-meta text-text-faint">{c.unavailable}</span>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

const STATUS_TONE: Record<AgentRunStatus, string> = {
  proposed: 'text-status-waiting',
  approved: 'text-status-review',
  running: 'text-accent-cyan',
  succeeded: 'text-status-done',
  failed: 'text-status-failed',
  rejected: 'text-text-faint',
  expired: 'text-text-faint',
  withdrawn: 'text-text-faint',
}

// RunRow is one audit entry, expandable into the script, the grant, and the log
// — or, while still proposed, into the approval card.
function RunRow({
  run,
  expanded,
  onToggle,
}: {
  run: AgentRun
  expanded: boolean
  onToggle: () => void
}) {
  const detail = useRun(expanded ? run.id : undefined)
  const full = detail.data ?? run
  const log = useRunLog(expanded ? run.id : undefined, full.status === 'running')
  const start = useStartRun()
  const { data: me } = useUser()
  const caps = useRunCapabilities()
  const capMeta = (name: string) => caps.data?.capabilities.find((c) => c.name === name)

  return (
    <div className="rounded-lg border border-border-hairline bg-surface-card">
      {/* The chat link sits OUTSIDE the toggle button: a link nested in a button
          is invalid markup, and clicking it would also expand the row. */}
      <div className="flex items-center gap-2 pr-3">
        <button
          type="button"
          onClick={onToggle}
          className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1 px-3 py-2 text-left"
        >
          {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
          <span className="type-meta text-text-faint">#{run.id}</span>
          <span className={cn('type-meta font-medium', STATUS_TONE[run.status])}>{run.status}</span>
          {run.exitCode !== undefined && (
            <span className="type-meta text-text-faint">exit {run.exitCode}</span>
          )}
          <span className="min-w-0 flex-1 truncate type-body text-text-body">{run.intent}</span>
          <CapabilityChips capabilities={run.capabilities} compact />
          <span className="type-meta text-text-faint">{run.lineCount}L</span>
          <span className="type-meta text-text-faint">{timeAgo(run.createdAt)}</span>
        </button>
        <RunOwner run={run} sizePx={20} className="max-w-40" />
        <Link
          to={`/chat/${encodeURIComponent(runChatRouteId(run))}`}
          className="flex-none text-text-faint hover:text-text-strong"
          title="Open the conversation this was proposed in"
        >
          <MessageSquare size={14} />
        </Link>
      </div>

      {/* A pending proposal expands into the review card, so the audit feed is
          never a dead end for a run someone else owns. */}
      {expanded && full.status === 'proposed' && (
        <div className="border-t border-border-hairline py-3">
          <RunApprovalCard run={full} fill />
        </div>
      )}

      {expanded && full.status !== 'proposed' && (
        <div className="border-t border-border-hairline px-3 py-2">
          <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 type-ui">
            <dt className="text-text-faint">Session</dt>
            <dd className="min-w-0 type-code text-text-body">
              <Link
                to={`/chat/${encodeURIComponent(runChatRouteId(run))}`}
                className="hover:underline"
              >
                {run.vesselName}
              </Link>
            </dd>
            <dt className="text-text-faint">Owner</dt>
            <dd className="text-text-body">
              {run.authorName ? `${run.authorName} · ${run.authorEmail}` : run.authorEmail || '—'}
            </dd>
            {/* approver_email records whoever DECIDED, rejections included, so a
                rejected run must not be labelled (or badged) as approved. */}
            <dt className="text-text-faint">
              {run.status === 'rejected' ? 'Rejected by' : 'Approved by'}
            </dt>
            <dd className="text-text-body">
              {run.approverEmail ? (
                <span className="flex items-center gap-1">
                  {run.status === 'rejected' ? (
                    <X size={12} className="text-text-faint" />
                  ) : (
                    <ShieldCheck size={12} className="text-status-done" />
                  )}
                  {run.approverEmail}
                  {run.approvedAt && <span className="text-text-faint">{timeAgo(run.approvedAt)}</span>}
                </span>
              ) : (
                '—'
              )}
            </dd>
            <dt className="text-text-faint">Grant</dt>
            <dd className="text-text-body">
              {run.runsUsed}/{run.maxRuns} used
              {run.grantExpiresAt && (
                <span className="text-text-faint"> · {isFuture(run.grantExpiresAt) ? `window ends in ${timeUntil(run.grantExpiresAt)}` : 'window closed'}</span>
              )}
            </dd>
            <dt className="text-text-faint">Capabilities</dt>
            <dd className="min-w-0">
              <CapabilityChips capabilities={run.capabilities} capMeta={capMeta} />
            </dd>
            {full.blastRadius && (
              <>
                <dt className="text-text-faint">Blast radius</dt>
                <dd className="text-text-body">{full.blastRadius}</dd>
              </>
            )}
            {run.rejectReason && (
              <>
                <dt className="text-text-faint">{run.status === 'withdrawn' ? 'Withdrawn' : 'Rejected'}</dt>
                <dd className="text-text-body">{run.rejectReason}</dd>
              </>
            )}
            <dt className="text-text-faint">sha256</dt>
            <dd className="min-w-0 truncate type-code text-text-faint">{run.sha256}</dd>
          </dl>

          {full.script && (
            <pre className="mt-2 max-h-72 overflow-auto rounded-lg bg-surface-inset p-3 type-code text-text-strong">
              {full.script}
            </pre>
          )}

          {log.data && (log.data.log || log.data.events.length > 0) && (
            <div className="mt-2">
              <div className="flex items-center gap-1.5 type-label text-text-faint">
                <Terminal size={11} />
                Output
              </div>
              {log.data.log ? (
                <pre className="mt-1 max-h-72 overflow-auto rounded-lg bg-surface-inset p-3 type-code text-text-body">
                  {log.data.log}
                </pre>
              ) : (
                <p className="mt-1 type-meta text-text-faint">No output recorded.</p>
              )}
              <ul className="mt-1 flex flex-col gap-0.5 type-code text-text-faint">
                {log.data.events.map((e) => (
                  <li key={e.seq}>
                    {e.at} · {e.kind}
                    {e.actor && ` · ${e.actor}`}
                    {e.body && ` · ${e.body}`}
                  </li>
                ))}
              </ul>
            </div>
          )}

          {/* Re-run, for a grant that still has budget and time. Nothing here can
              create authority — the button is only offered while the server says
              the existing grant would still permit an execution. */}
          {full.runnable && (isRunOwner(run, me?.id) || me?.role === 'admin') && (
            <div className="mt-2 flex items-center gap-2">
              <button
                type="button"
                onClick={() => !start.isPending && start.mutate({ id: run.id })}
                disabled={start.isPending}
                className="flex items-center gap-1.5 rounded-lg border border-border-strong px-3 py-1.5 type-ui font-medium text-text-strong hover:bg-surface-hover disabled:opacity-40"
              >
                <Play size={12} />
                {start.isPending ? 'Starting…' : `Run again (${run.maxRuns - run.runsUsed} left)`}
              </button>
              {start.isError && (
                <span className="type-meta text-status-failed">
                  {(start.error as Error).message}
                </span>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
