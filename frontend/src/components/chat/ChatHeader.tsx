import { useEffect, useState } from 'react'
import { ArrowLeftRight, ChevronLeft, ChevronsRight, GitBranchPlus, Info, PanelRight, Pin, PinOff, X } from 'lucide-react'
import type { Chat, ChatWaitingOn, Session } from '@/api/types'
import { PHASE_LABEL, isWaiting, isWorking, limitResumeAt, needsYou, usageLimited, workingSince } from '@/lib/sessions'
import { clockTime, compactDuration, formatElapsed } from '@/lib/format'
import { StageTabs, type StageTabSpec } from '@/components/chat/StageTabs'
import { RetitleButton } from '@/components/chat/RetitleButton'
import { ChatLineage } from '@/components/chat/ChatLineage'
import { CHAT_VIEW } from '@/lib/stage'
import { cn } from '@/lib/utils'
import { useLayoutParts } from '@/lib/layoutParts'
import { MediaToggle } from '@/components/chat/MediaPanel'
import type { ChatAgent } from '@/lib/providers'

export interface ChatHeaderProps {
  chat: Chat
  session?: Session
  agent?: ChatAgent
  sessionKey: string
  title: string
  canRetitle: boolean
  isMobile: boolean
  onBack: () => void
  stage?: { tabs: StageTabSpec[]; view: string; onChange: (view: string) => void }
  fork?: { onFork: () => void; pending: boolean }
  pinToView?: { pinned: boolean; onToggle: () => void }
  drawer: { open: boolean; onToggle: () => void }
  media?: { open: boolean; onToggle: () => void }
  side?: { onCollapse?: () => void; onSwap?: () => void; onClose?: () => void }
}

export function BackButton({ onBack }: { onBack: () => void }) {
  return (
    <button
      onClick={onBack}
      aria-label="Back to chats"
      className="-ml-1 flex size-9 flex-none items-center justify-center rounded-lg text-text-muted active:bg-surface-hover md:hidden"
    >
      <ChevronLeft size={22} />
    </button>
  )
}

export function ChatHeader({
  chat,
  session,
  title,
  canRetitle,
  isMobile,
  onBack,
  stage,
  fork,
  pinToView,
  drawer,
  media,
  side,
}: ChatHeaderProps) {
  return (
    <>
      <header className="@container flex h-14 flex-none items-center gap-2 border-b border-border-hairline px-3 md:gap-3 md:px-5">
        <BackButton onBack={onBack} />
        <div className="flex min-w-0 flex-1 items-center gap-1">
          <h1 className="min-w-0 truncate type-heading text-text-strong">{title}</h1>
          {canRetitle && <RetitleButton chatId={chat.id} title={title} />}
        </div>
        <StatusPill session={session} chatId={chat.id} waitingOn={chat.waitingOn} />
        {stage && <StageTabs {...stage} className="max-sm:hidden" />}
        {fork && (
          <button
            onClick={fork.onFork}
            disabled={fork.pending}
            aria-label="Fork chat"
            title="Fork — continue this conversation separately, in the same session"
            className="rounded-md p-2 text-text-muted hover:bg-surface-hover hover:text-text-strong disabled:opacity-50"
          >
            <GitBranchPlus size={16} />
          </button>
        )}
        {pinToView && <PinToViewButton {...pinToView} />}
        {media && <MediaToggle {...media} />}
        <DrawerToggle {...drawer} isMobile={isMobile} />
        {side && <SideControls {...side} />}
      </header>
      {stage && <StageTabs {...stage} className="mx-3 my-2 sm:hidden [&>button]:flex-1" />}
      {(!stage || stage.view === CHAT_VIEW) && (
        <ChatLineage chat={chat} className="flex-none border-b border-border-hairline px-5 py-2" />
      )}
    </>
  )
}

export function PinToViewButton({ pinned, onToggle }: { pinned: boolean; onToggle: () => void }) {
  return (
    <button
      onClick={onToggle}
      aria-label={pinned ? 'Unpin chat from view' : 'Pin chat to view'}
      aria-pressed={pinned}
      title={
        pinned
          ? 'Unpin — opening another chat replaces this one again'
          : 'Pin to view — keep this chat on screen when you open another'
      }
      className={cn(
        'rounded-md p-2 hover:bg-surface-hover',
        pinned ? 'text-primary' : 'text-text-muted hover:text-text-strong',
      )}
    >
      {pinned ? <PinOff size={16} /> : <Pin size={16} />}
    </button>
  )
}

export function DrawerToggle({ open, onToggle, isMobile }: { open: boolean; onToggle: () => void; isMobile: boolean }) {
  const title = useLayoutParts().drawer?.title ?? 'Context'
  return (
    <button
      onClick={onToggle}
      aria-label={`Toggle ${title.toLowerCase()}`}
      title={title}
      aria-pressed={open}
      className={cn(
        'rounded-md p-2 hover:bg-surface-hover',
        open ? 'text-primary' : 'text-text-muted hover:text-text-strong',
      )}
    >
      {isMobile ? <Info size={18} /> : <PanelRight size={16} />}
    </button>
  )
}

export function SideControls({ onCollapse, onSwap, onClose }: NonNullable<ChatHeaderProps['side']>) {
  return (
    <>
      {onCollapse && (
        <button
          onClick={onCollapse}
          aria-label="Collapse side chat"
          title="Collapse this pane to the edge"
          className="rounded-md p-2 text-text-muted hover:bg-surface-hover hover:text-text-strong"
        >
          <ChevronsRight size={16} />
        </button>
      )}
      {onSwap && (
        <button
          onClick={onSwap}
          aria-label="Swap panes"
          title="Swap with the main pane"
          className="rounded-md p-2 text-text-muted hover:bg-surface-hover hover:text-text-strong"
        >
          <ArrowLeftRight size={16} />
        </button>
      )}
      {onClose && (
        <button
          onClick={onClose}
          aria-label="Close side chat"
          title="Close this pane"
          className="rounded-md p-2 text-text-muted hover:bg-surface-hover hover:text-text-strong"
        >
          <X size={16} />
        </button>
      )}
    </>
  )
}

// limitLabel names a usage-limited chat, with when Poseidon continues it when that is scheduled.
function limitLabel(session: Session, chatId?: string, label = 'Usage limit'): string {
  const at = limitResumeAt(session, chatId)
  return at ? `${label} · continues ${clockTime(at)}` : label
}

export function StatusPill({
  session,
  chatId,
  waitingOn,
  variant = 'inline',
}: {
  session?: Session
  // Omitted: the whole vessel.
  chatId?: string
  waitingOn?: ChatWaitingOn
  variant?: 'inline' | 'pill' | 'dot'
}) {
  const working = !!session && isWorking(session, chatId)
  const since = working ? workingSince(session, chatId) : undefined
  const [now, setNow] = useState(0)
  useEffect(() => {
    if (variant !== 'pill' || !since) return
    const tick = () => setNow(Date.now())
    const first = setTimeout(tick)
    const id = setInterval(tick, 1000)
    return () => {
      clearTimeout(first)
      clearInterval(id)
    }
  }, [variant, since])

  if (!session) return null

  if (variant === 'dot') {
    const [label, tone] = working
      ? ['Working', 'bg-accent-live animate-pulse']
      : isWaiting(session, chatId) || needsYou(session, chatId)
        ? ['Needs you', 'bg-status-waiting']
        : usageLimited(session, chatId)
          ? [limitLabel(session, chatId), 'bg-status-failed']
          : session.phase === 'Failed'
            ? ['Failed', 'bg-status-failed']
            : ['Idle', 'bg-border-strong']
    return <span role="img" aria-label={label} title={label} className={cn('size-2 flex-none rounded-full', tone)} />
  }

  if (variant === 'pill') {
    const pill = (tone: string, children: React.ReactNode, live?: boolean) => (
      <span className={cn('inline-flex min-w-0 flex-none items-center gap-1.5 rounded-full border px-2 py-0.5 type-ui font-medium', tone)}>
        <span className={cn('size-1.5 flex-none rounded-full bg-current', live && 'animate-pulse')} />
        {children}
      </span>
    )
    if (working) {
      const elapsed = since && now ? Math.max(0, now - new Date(since).getTime()) : 0
      return pill(
        'border-accent-live/30 bg-accent-live/10 text-accent-live',
        <>
          <span className={cn(elapsed && 'max-sm:hidden')}>Working</span>
          {elapsed ? <span className="tabular-nums">{formatElapsed(elapsed)}</span> : null}
        </>,
        true,
      )
    }
    if (isWaiting(session, chatId) || needsYou(session, chatId)) {
      return pill('border-status-waiting/30 bg-status-waiting/10 text-status-waiting', 'Needs you', true)
    }
    if (usageLimited(session, chatId)) {
      return pill('border-status-failed/30 bg-status-failed/10 text-status-failed', limitLabel(session, chatId))
    }
    if (waitingOn) {
      const tip = waitingOn.what ? `Waiting on ${waitingOn.who}: ${waitingOn.what}` : `Waiting on ${waitingOn.who}`
      return pill(
        'border-border-hairline text-text-muted',
        <span className="max-w-[28ch] truncate" title={tip}>
          Waiting on {waitingOn.who}
        </span>,
      )
    }
    return pill(
      cn('border-border-hairline text-text-muted', session.phase === 'Failed' && 'text-status-failed'),
      session.phase === 'Running' ? 'Idle' : session.phase,
    )
  }

  // Inline variant checks isWaiting only (needsYou includes Failed, which must keep its phase label).
  if (working) {
    return (
      <span className="inline-flex items-center gap-1.5 type-ui text-accent-live">
        <span className="size-2 animate-pulse rounded-full bg-accent-live" />
        working{since ? ` ${compactDuration(since)}` : ''}
      </span>
    )
  }
  if (isWaiting(session, chatId)) {
    return (
      <span className="inline-flex items-center gap-1.5 type-ui text-status-waiting">
        <span className="size-2 animate-pulse rounded-full bg-status-waiting" />
        awaiting your input
      </span>
    )
  }
  if (waitingOn) {
    return (
      <span className="inline-flex items-center gap-1.5 type-ui text-text-muted" title={waitingOn.what}>
        <span className="size-2 rounded-full bg-current opacity-70" />
        waiting on {waitingOn.who}
      </span>
    )
  }
  if (session.phase !== 'Failed' && usageLimited(session, chatId)) {
    return (
      <span className="inline-flex items-center gap-1.5 type-ui text-status-failed">
        <span className="size-2 rounded-full bg-current opacity-70" />
        {limitLabel(session, chatId, 'usage limit')}
      </span>
    )
  }
  const tone =
    session.phase === 'Running'
      ? 'text-status-running'
      : session.phase === 'Failed'
        ? 'text-status-failed'
        : 'text-text-muted'
  return (
    <span className={cn('inline-flex items-center gap-1.5 type-ui', tone)} title={session.phase === 'Failed' ? session.failureReason : undefined}>
      <span className="size-2 rounded-full bg-current opacity-70" />
      {PHASE_LABEL[session.phase]}
    </span>
  )
}
