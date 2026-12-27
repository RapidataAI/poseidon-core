import type { ReactNode } from 'react'
import { AlertTriangle, ChevronRight, Loader2, Lock, RotateCw, Users } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { useHoldWhileLooking, useInlineUndo } from '@/lib/pendingAction'
import { cn } from '@/lib/utils'
import { displayName, SHARE_EDIT, shareKey, type ChatPeople } from '../chatRowActions'
import { count, joinNames, type SessionState } from './session'

const OFF_NAMED = 4

const ROW =
  'flex w-full items-center gap-3 rounded-lg px-3 py-2.5 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/50'

function RowIcon({ children, tone = 'quiet' }: { children: ReactNode; tone?: 'quiet' | 'warn' }) {
  return (
    <span
      className={cn(
        'inline-flex size-8 flex-none items-center justify-center rounded-full',
        tone === 'warn' ? 'bg-status-pending/15 text-status-pending' : 'bg-surface-hover text-text-muted',
      )}
    >
      {children}
    </span>
  )
}

function Lines({ title, meta }: { title: ReactNode; meta?: ReactNode }) {
  return (
    <span className="min-w-0 flex-1">
      <span className="block type-ui font-medium text-text-strong">{title}</span>
      {meta && <span className="block type-meta text-text-muted">{meta}</span>}
    </span>
  )
}

// SessionRow is the Access page's one line about the session: quiet when private or shared, loud only while
// the first editor can still be undone.
export function SessionRow({
  state,
  people,
  onOpen,
  onRetry,
}: {
  state: SessionState
  people: ChatPeople
  onOpen: () => void
  onRetry: () => void
}) {
  switch (state.kind) {
    case 'none':
      return null
    case 'host':
      return (
        <div className={ROW}>
          <RowIcon>
            <Users size={15} />
          </RowIcon>
          <Lines
            title={`Runs on ${displayName(state.host)}'s session`}
            meta={`${displayName(state.host)} decides what editors can use there.`}
          />
        </div>
      )
    case 'loading':
      return (
        <div className={ROW}>
          <RowIcon>
            <Loader2 size={15} className="animate-spin" />
          </RowIcon>
          <Lines title="Checking this session…" />
        </div>
      )
    case 'error':
      return (
        <div className={ROW} role="alert">
          <RowIcon tone="warn">
            <AlertTriangle size={15} />
          </RowIcon>
          <Lines title="Couldn't load this session's limits" />
          <Button variant="ghost" size="sm" onClick={onRetry}>
            <RotateCw /> Retry
          </Button>
        </div>
      )
    case 'unknown':
      if (state.pending.length > 0) return <PendingPanel state={state} people={people} onOpen={onOpen} onRetry={onRetry} />
      return (
        <div className={ROW}>
          <RowIcon tone="warn">
            <AlertTriangle size={15} />
          </RowIcon>
          <Lines title="Couldn't check this session" meta="Assume adding an editor shares it for good." />
        </div>
      )
    case 'pending':
      return <PendingPanel state={state} people={people} onOpen={onOpen} onRetry={onRetry} />
    case 'private':
    case 'shared': {
      const n = count(state.off.length, 'capability', 'capabilities')
      const meta = state.kind === 'shared' ? `${n} off while others can edit` : `Adding an editor turns off ${n}`
      return (
        <button type="button" onClick={onOpen} className={cn(ROW, 'hover:bg-surface-hover')}>
          <RowIcon>{state.kind === 'shared' ? <Users size={15} /> : <Lock size={15} />}</RowIcon>
          <Lines
            title={state.kind === 'shared' ? 'Shared session' : 'Private session'}
            meta={state.stale ? `${meta} · Couldn't refresh` : meta}
          />
          <ChevronRight size={16} className="flex-none text-text-faint" />
        </button>
      )
    }
  }
}

// PendingPanel is the first editor's warning and its Undo, on both pages; reading it holds every undo window.
// Without onOpen it leaves out Review limits and the restart note, which the Session page shows itself.
export function PendingPanel({
  state,
  people,
  onOpen,
  onRetry,
}: {
  state: Extract<SessionState, { kind: 'pending' | 'unknown' }>
  people: ChatPeople
  onOpen?: () => void
  onRetry: () => void
}) {
  const hold = useHoldWhileLooking()
  const undoable = state.pending.filter(people.canUndo)
  useInlineUndo(
    SHARE_EDIT,
    undoable.map((p) => shareKey(people.chatId, p.id)),
  )
  const names = joinNames(state.pending.map(displayName))
  const whom = state.pending.length === 1 ? `${names} an editor` : `${names} editors`
  const off = state.kind === 'pending' ? state.off : []
  const named = off.slice(0, OFF_NAMED).map((c) => c.label)
  const more = off.length - named.length
  return (
    <div role="status" {...hold} className="rounded-lg border border-primary/30 bg-primary/10 px-3.5 py-3">
      <p className="type-ui font-medium text-text-strong">
        {state.kind === 'pending' ? `Making ${whom} shares this session for good.` : `Making ${whom} may share this session for good.`}
      </p>
      {off.length > 0 && (
        <p className="mt-1 type-meta text-text-body">
          <span className="font-semibold text-text-strong">Switched off: </span>
          {named.join(', ')}
          {more > 0 && ` +${more}`}
        </p>
      )}
      {state.kind === 'pending' && state.policy === 'loading' && (
        <p className="mt-1 flex items-center gap-1.5 type-meta text-text-muted">
          <Loader2 size={12} className="animate-spin" /> Checking what switches off…
        </p>
      )}
      {state.kind === 'pending' && state.policy === 'error' && (
        <p role="alert" className="mt-1 type-meta text-status-failed">
          Couldn't load what switches off
        </p>
      )}
      {onOpen && state.kind === 'pending' && state.leaks && (
        <p className="mt-1 type-meta text-text-muted">Secrets it already loaded stay until you restart it.</p>
      )}
      <div className="mt-2.5 flex flex-wrap items-center gap-2">
        {undoable.length > 0 && (
          <Button size="xs" variant="outline" className="bg-surface-panel" onClick={() => undoable.forEach((p) => people.cancel(p))}>
            {undoable.length > 1 ? 'Undo all' : 'Undo'}
          </Button>
        )}
        {state.kind === 'pending' && state.policy === 'error' && (
          <Button size="xs" variant="ghost" className="text-text-body" onClick={onRetry}>
            <RotateCw /> Retry
          </Button>
        )}
        {onOpen && state.kind === 'pending' && (
          <Button size="xs" variant="ghost" className="text-text-body" onClick={onOpen}>
            Review limits <ChevronRight />
          </Button>
        )}
      </div>
    </div>
  )
}
