import { useEffect, type CSSProperties } from 'react'
import { Link } from 'react-router-dom'
import { Check, TriangleAlert, Undo2, X } from 'lucide-react'
import { keyHint, useKeyCommand } from '@/lib/keymap'
import { NOTICE_MS, dropNotice, useNotices, type Notice } from '@/lib/notice'
import { UNDO_MS, undoAction, useHoldWhileLooking, useToastActions, type PendingAction } from '@/lib/pendingAction'
import { cn } from '@/lib/utils'

// UndoToast lists every action still inside its window, each with its own countdown and Undo, and what a
// finished one made or why it failed, on every page:
// a card in the corner, full width above MobileTabBar (about 3.75rem) on a phone.
export function UndoToast() {
  const { actions, paused } = useToastActions()
  const notices = useNotices()
  useKeyCommand('undo', () => undoAction() || false)
  if (actions.length === 0 && notices.length === 0) return null
  return <UndoCard actions={actions} notices={notices} paused={paused} />
}

// UndoCard mounts only while it lists something, so its hold ends when the last one leaves it.
function UndoCard({ actions, notices, paused }: { actions: PendingAction[]; notices: Notice[]; paused: boolean }) {
  const hold = useHoldWhileLooking()
  return (
    <div
      role="status"
      data-undo-toast
      {...hold}
      className="fixed inset-x-2 bottom-[calc(4.25rem+env(safe-area-inset-bottom))] z-[60] pointer-events-auto flex flex-col overflow-hidden rounded-xl border border-border-hairline bg-surface-panel pb-1 text-text-body shadow-2xl md:inset-x-auto md:bottom-4 md:right-4 md:w-80"
    >
      {actions.length > 0 && (
        <div className="flex items-center gap-2 border-b border-border-hairline py-1 pl-3 pr-1">
          <span className="mr-auto type-label text-text-muted">{paused ? 'Held while you look' : 'Sending in a moment'}</span>
          {keyHint('undo') && (
            <kbd className="hidden rounded border border-border-hairline px-1 type-code text-text-faint md:inline" title="Undo the last one">
              {keyHint('undo')}
            </kbd>
          )}
          {actions.length > 1 && (
            <button type="button" onClick={() => actions.forEach((a) => undoAction({ seq: a.seq }))} className="rounded px-2 py-1 type-ui font-semibold text-primary hover:bg-surface-hover">
              Undo all
            </button>
          )}
        </div>
      )}
      <ul className={cn('flex max-h-48 flex-col overflow-y-auto', actions.length === 0 && 'pt-1')}>
        {[...actions].reverse().map((a) => (
          <li key={a.seq} className="flex items-center gap-2.5 py-1 pl-3 pr-1 type-ui">
            <Ring paused={paused} />
            <span className="mr-auto min-w-0 truncate text-text-strong">{a.label}</span>
            <button
              type="button"
              aria-label={`Undo: ${a.label}`}
              onClick={() => undoAction({ seq: a.seq })}
              className="flex items-center gap-1 rounded px-2 py-1 font-semibold text-primary hover:bg-surface-hover"
            >
              <Undo2 size={13} /> Undo
            </button>
          </li>
        ))}
        {[...notices].reverse().map((n) => (
          <NoticeRow key={n.seq} notice={n} paused={paused} />
        ))}
      </ul>
    </div>
  )
}

function NoticeRow({ notice, paused }: { notice: Notice; paused: boolean }) {
  const { seq, label, link, error } = notice
  useEffect(() => {
    if (paused || error !== undefined) return
    const t = setTimeout(() => dropNotice(seq), NOTICE_MS)
    return () => clearTimeout(t)
  }, [seq, paused, error])
  if (error !== undefined) {
    return (
      <li className="flex items-start gap-2.5 py-1 pl-3 pr-1 type-ui">
        <TriangleAlert size={16} aria-hidden className="mt-0.5 flex-none text-status-failed" />
        <span className="mr-auto min-w-0">
          <span className="block truncate text-text-strong">Failed: {label}</span>
          <span className="line-clamp-3 break-words type-meta text-text-muted">{error}</span>
        </span>
        <button type="button" aria-label={`Dismiss: ${label}`} onClick={() => dropNotice(seq)} className="flex-none rounded p-1 text-text-faint hover:bg-surface-hover hover:text-text-strong">
          <X size={14} />
        </button>
      </li>
    )
  }
  return (
    <li className="flex items-center gap-2.5 py-1 pl-3 pr-1 type-ui">
      <Check size={16} aria-hidden className="flex-none text-text-faint" />
      <span className="mr-auto min-w-0 truncate text-text-strong">{label}</span>
      {link && (
        <Link to={link.href} onClick={() => dropNotice(seq)} className="flex-none rounded px-2 py-1 font-semibold text-primary hover:bg-surface-hover">
          {link.label}
        </Link>
      )}
    </li>
  )
}

// Ring counts the action's window down. It mounts when the action starts (the card is on every page), and
// pausing the animation with the timers keeps the two in step.
function Ring({ paused }: { paused: boolean }) {
  const style: CSSProperties = { animation: `rd-undo-ring ${UNDO_MS}ms linear forwards`, animationPlayState: paused ? 'paused' : 'running' }
  return (
    <svg viewBox="0 0 20 20" aria-hidden className="size-4 flex-none -rotate-90 text-text-faint">
      <circle cx="10" cy="10" r="8" fill="none" strokeWidth="2.5" className="stroke-current opacity-30" />
      <circle cx="10" cy="10" r="8" fill="none" strokeWidth="2.5" pathLength={100} strokeDasharray="100" className="stroke-primary" style={style} />
    </svg>
  )
}
