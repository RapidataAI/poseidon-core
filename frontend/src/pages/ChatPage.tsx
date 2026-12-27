import { useEffect, useRef, useState } from 'react'
import { Navigate, useNavigate, useParams } from 'react-router-dom'
import { ChevronLeft, ChevronsLeft, Plus, X } from 'lucide-react'
import type { ReactNode } from 'react'
import { chatRefMatches, chatRouteId } from '@/lib/chat'
import { isStartingRoute, useStartingChat } from '@/lib/startingChats'
import { agentInfo, isOwnChat, isWorking, needsYou } from '@/lib/sessions'
import {
  CHAT_SPLIT_MIN_WIDTH,
  closeSplit,
  insertSideChat,
  MAX_SIDE_CHATS,
  openToSide,
  replaceSideChat,
  toggleSplitCollapsed,
  useChatDrag,
  useSplitChats,
  type SplitChat,
} from '@/lib/splitChat'
import { cn } from '@/lib/utils'
import { useIsMobile, useMediaQuery } from '@/lib/useMediaQuery'
import { ChatConversation, StartingConversation } from '@/components/chat/ChatConversation'
import { useResolvedChat } from '@/components/chat/useResolvedChat'
import { ChatList } from '@/components/ChatList'
import { AccountSheet } from '@/components/AccountSheet'
import { NewChat } from '@/components/chat/NewChat'
import { RequestAccess } from '@/components/chat/RequestAccess'
import { TridentMark } from '@/components/TridentMark'
import { useRouteReady } from '@/telemetry/routeSpans'

// Panes narrower than this fraction of the shared flexible space stop being
// readable, so a divider can't push past it.
const MIN_PANE_FRAC = 0.12

// ChatPage is the conversation stage. With a :chatId it renders that chat's
// transcript + composer — plus every chat docked beside it (lib/splitChat),
// separated by draggable dividers, all fully live. Docking works VS Code style:
// drag a chat (sidebar row or tab) onto a pane's right half, "Open to the side"
// from the menus, or pin the chat you're already reading from its own header so
// the next one opens beside it. The index route is the Chat tab's home: on
// desktop the new-chat greeting (the rail already lists chats); on mobile the
// full-screen chat list, since the rail is hidden there and the list IS the
// screen.
export function ChatPage() {
  const { chatId } = useParams()
  const navigate = useNavigate()
  const isMobile = useIsMobile()
  const starting = useStartingChat(chatId)
  const { chat, session, gone, denied, loading } = useResolvedChat(isStartingRoute(chatId) ? undefined : chatId)
  const splitAll = useSplitChats()
  const allowSplit = useMediaQuery(`(min-width: ${CHAT_SPLIT_MIN_WIDTH}px)`)
  const draggedChat = useChatDrag()
  useRouteReady('/', !chatId)
  useRouteReady('/chat/:id', false, denied ? 'denied' : chatId && !isStartingRoute(chatId) && !loading && !chat ? 'failed' : undefined)

  const openLabel = chat?.title || chat?.preview || chat?.vessel || 'New chat'

  const docTitle = chat?.title || (chat && isOwnChat(chat, session) ? session?.summary : undefined) || chat?.preview || chat?.vessel
  useEffect(() => {
    if (!docTitle) return
    document.title = `${docTitle} · Poseidon`
    return () => {
      document.title = 'Poseidon'
    }
  }, [docTitle])

  // Exclude the routed chat from docked panes so the same conversation never panes twice.
  const sides = splitAll.filter((sc) => !chatRefMatches(sc.id, chat, chatId))
  const splitDocked = !!chatId && !!chat && sides.length > 0 && allowSplit

  // Pane widths: one fraction per *expanded* pane (the routed one + each
  // non-collapsed dock), summing to 1. Reset to equal shares whenever the number
  // of expanded panes changes — the sanctioned derive-state-during-render
  // pattern, so no effect and no flicker.
  const nExpanded = splitDocked ? 1 + sides.filter((s) => !s.collapsed).length : 1
  const [fracState, setFracState] = useState<{ n: number; fracs: number[] }>({ n: 1, fracs: [1] })
  if (fracState.n !== nExpanded) {
    setFracState({ n: nExpanded, fracs: Array(nExpanded).fill(1 / nExpanded) })
  }
  const fracs = fracState.fracs

  const stageRef = useRef<HTMLDivElement>(null)
  // The divider drag in flight: which boundary, where it started, and the widths
  // it started from — deltas apply to the snapshot so the drag doesn't compound.
  const dividerDrag = useRef<{ index: number; startX: number; startFracs: number[] } | null>(null)
  const applyDividerDelta = (index: number, startFracs: number[], deltaFrac: number) => {
    const give = Math.max(
      -(startFracs[index] - MIN_PANE_FRAC),
      Math.min(deltaFrac, startFracs[index + 1] - MIN_PANE_FRAC),
    )
    const next = startFracs.slice()
    next[index] += give
    next[index + 1] -= give
    setFracState({ n: startFracs.length, fracs: next })
  }
  useEffect(() => {
    if (!splitDocked) return
    const move = (e: PointerEvent) => {
      const d = dividerDrag.current
      const rect = stageRef.current?.getBoundingClientRect()
      if (!d || !rect || rect.width <= 0) return
      applyDividerDelta(d.index, d.startFracs, (e.clientX - d.startX) / rect.width)
    }
    const up = () => {
      dividerDrag.current = null
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
    return () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
    }
  }, [splitDocked])

  // The drop zone the pointer is over during a chat drag, as the side-list index
  // the drop would insert at. Cleared during render once the drag ends (same
  // derive-during-render pattern as the widths above).
  const [dropAt, setDropAt] = useState<number | null>(null)
  if (dropAt !== null && !draggedChat) setDropAt(null)

  if (!chatId) return isMobile ? <MobileChatHome /> : <NewChat />
  // A reload loses the in-memory start; the chat, if created, is in the sidebar.
  if (isStartingRoute(chatId)) return starting ? <StartingConversation start={starting} /> : <Navigate to="/" replace />
  if (!chat) {
    return (
      <div className="flex h-full items-center justify-center type-body text-text-faint">
        {loading ? 'Loading…' : denied ? <RequestAccess chatId={chatId} /> : 'Chat not found.'}
      </div>
    )
  }

  const primaryRouteId = chatRouteId(chat)
  const isRoutedChat = (id: string) => chatRefMatches(id, chat, chatId)
  // Pin-to-view: dock the chat being read *from inside it*, so the next chat the
  // reader opens lands beside it instead of replacing it. While it stays the
  // routed pane the dock is filtered out of `sides`, so pinning changes nothing
  // on screen until they navigate on — which is the whole point of doing it here
  // rather than from the other chat's menu.
  const pinnedToView = splitAll.some((sc) => isRoutedChat(sc.id))
  // At the cap the reader already has the maximum number of conversations on
  // screen, and a pin there would silently evict a pane they can see — so the
  // toggle is only offered while there's room (unpinning always is).
  const canPinToView = allowSplit && (pinnedToView || sides.length < MAX_SIDE_CHATS)
  const onTogglePinToView = () => {
    if (pinnedToView) {
      for (const sc of splitAll.filter((sc) => isRoutedChat(sc.id))) closeSplit(sc.id)
      return
    }
    openToSide(primaryRouteId, openLabel)
  }
  // Drop zones only make sense for a chat that isn't already the routed pane.
  const dropEligible = allowSplit && !!draggedChat && !isRoutedChat(draggedChat.id)
  const dropChat = (insertAt: number) => {
    if (!draggedChat) return
    // Index into the list *without* the dragged chat — insertSideChat removes it
    // before inserting, so a re-home to the right doesn't land one slot off.
    const at = sides.slice(0, insertAt).filter((s) => s.id !== draggedChat.id).length
    insertSideChat(draggedChat.id, draggedChat.label, at)
    setDropAt(null)
  }
  // dropZone overlays a pane's right half while a chat drag is in flight; a drop
  // docks the dragged chat immediately after that pane.
  const dropZone = (paneIndex: number) =>
    dropEligible && (
      <div
        className={cn(
          'absolute inset-y-0 right-0 z-10 w-1/2',
          dropAt === paneIndex && 'border-l-2 border-primary bg-primary/10',
        )}
        onDragOver={(e) => {
          e.preventDefault()
          e.dataTransfer.dropEffect = 'move'
          setDropAt(paneIndex)
        }}
        onDragLeave={() => setDropAt((v) => (v === paneIndex ? null : v))}
        onDrop={(e) => {
          e.preventDefault()
          dropChat(paneIndex)
        }}
      />
    )

  const primary = (
    <ChatConversation
      key={chat.id}
      chat={chat}
      session={session}
      gone={gone}
      pinnedToView={pinnedToView}
      onTogglePinToView={canPinToView ? onTogglePinToView : undefined}
    />
  )
  if (!splitDocked) {
    // No dock yet — but during a drag the primary pane still offers the zone that
    // creates the first split.
    return (
      <div ref={stageRef} className="relative flex h-full min-w-0">
        <div className="flex min-w-0 flex-1 flex-col">{primary}</div>
        {dropZone(0)}
      </div>
    )
  }

  // Swap: the docked chat takes the route (the pane with the URL, the stage,
  // the tab highlight) and the routed one docks into its slot — both stay on
  // screen, they just trade places.
  const onSwapSide = (sc: SplitChat) => {
    replaceSideChat(sc.id, { id: primaryRouteId, label: openLabel })
    navigate(`/chat/${encodeURIComponent(sc.id)}`)
  }

  // Assemble the pane row: expanded panes sized by their fraction, collapsed
  // panes as rails, and a draggable divider between directly adjacent expanded
  // panes (a rail is its own separator).
  const items: ReactNode[] = []
  let expIdx = -1
  let prevExpanded = false
  const panes: Array<{ sc?: SplitChat }> = [{}, ...sides.map((sc) => ({ sc }))]
  panes.forEach((pane, paneIndex) => {
    const sc = pane.sc
    if (sc?.collapsed) {
      items.push(
        <CollapsedSideRail
          key={`rail-${sc.id}`}
          routeId={sc.id}
          label={sc.label}
          onExpand={() => toggleSplitCollapsed(sc.id)}
        />,
      )
      prevExpanded = false
      return
    }
    expIdx += 1
    if (prevExpanded) {
      const index = expIdx - 1
      items.push(
        // Draggable split divider — keyboard-operable (arrow keys ± 2%, Home
        // evens this boundary out) so it isn't mouse-only (WCAG 2.1.1 / 2.5.5).
        <div
          key={`divider-${paneIndex}`}
          role="separator"
          aria-orientation="vertical"
          aria-label="Resize chat panes"
          aria-valuenow={Math.round(fracs[index] * 100)}
          aria-valuemin={Math.round(MIN_PANE_FRAC * 100)}
          aria-valuemax={100}
          tabIndex={0}
          onPointerDown={(e) => {
            dividerDrag.current = { index, startX: e.clientX, startFracs: fracs }
            e.currentTarget.setPointerCapture?.(e.pointerId)
          }}
          onKeyDown={(e) => {
            if (e.key === 'ArrowLeft') applyDividerDelta(index, fracs, -0.02)
            else if (e.key === 'ArrowRight') applyDividerDelta(index, fracs, 0.02)
            else if (e.key === 'Home')
              applyDividerDelta(index, fracs, (fracs[index + 1] - fracs[index]) / 2)
          }}
          className="w-1 flex-none cursor-col-resize bg-border-hairline transition-colors hover:bg-border-strong focus:outline-none focus-visible:bg-primary"
        />,
      )
    }
    prevExpanded = true
    items.push(
      <div
        key={sc ? `pane-${sc.id}` : 'pane-primary'}
        className="relative flex min-w-0 flex-col"
        style={{ flexGrow: fracs[expIdx], flexBasis: 0 }}
      >
        {sc ? <SideChatPane sc={sc} onSwap={() => onSwapSide(sc)} /> : primary}
        {dropZone(paneIndex)}
      </div>,
    )
  })

  return (
    <div ref={stageRef} className="flex h-full min-w-0">
      {items}
    </div>
  )
}

// SideChatPane hosts one docked conversation: the routed pane's ChatConversation without the stage's
// other views. An unresolvable chat (deleted, or a stale id) degrades to a frame that can be closed.
function SideChatPane({ sc, onSwap }: { sc: SplitChat; onSwap: () => void }) {
  const { chat, session, gone, denied, loading } = useResolvedChat(sc.id)
  if (!chat) {
    return (
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        <header className="flex h-14 flex-none items-center gap-2 border-b border-border-hairline px-3 md:px-5">
          <span className="min-w-0 flex-1 truncate type-heading text-text-strong">
            {loading ? 'Loading…' : denied ? 'No access' : 'Chat not found'}
          </span>
          <button
            onClick={() => closeSplit(sc.id)}
            aria-label="Close side chat"
            className="rounded-md p-2 text-text-muted hover:bg-surface-hover hover:text-text-strong"
          >
            <X size={16} />
          </button>
        </header>
        <div className="flex flex-1 items-center justify-center type-body text-text-faint">
          {loading ? '' : denied ? <RequestAccess chatId={sc.id} /> : 'This chat is no longer available.'}
        </div>
      </div>
    )
  }
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      <ChatConversation
        key={chat.id}
        chat={chat}
        session={session}
        gone={gone}
        sidePane
        onCollapseSide={() => toggleSplitCollapsed(sc.id)}
        onSwapSide={onSwap}
        onCloseSide={() => closeSplit(sc.id)}
      />
    </div>
  )
}

// CollapsedSideRail is a docked chat tucked away: a slim clickable strip in its
// slot carrying the chat's status dot and title, so what's parked there stays
// identifiable. The conversation itself is unmounted while collapsed (no stream,
// no read-acknowledge); expanding brings it back exactly where it was docked.
function CollapsedSideRail({
  routeId,
  label,
  onExpand,
}: {
  routeId: string
  label: string
  onExpand: () => void
}) {
  const { chat, session } = useResolvedChat(routeId)
  const agent = agentInfo(session)
  const working = session && chat ? isWorking(session, chat.id) : false
  const needsInput = session && chat ? needsYou(session, chat.id) : false
  const color = working
    ? 'var(--accent-live)'
    : needsInput
      ? 'var(--status-waiting)'
      : session?.phase === 'Sleeping'
        ? 'var(--status-sleeping)'
        : agent.tintVar
  const title =
    chat?.title ||
    (chat && isOwnChat(chat, session) ? session?.summary : undefined) ||
    chat?.preview ||
    label ||
    'Chat'
  return (
    <button
      onClick={onExpand}
      aria-label={`Expand side chat: ${title}`}
      title={`${title} — click to expand`}
      className="flex h-full w-9 flex-none flex-col items-center gap-2.5 border-l border-border-hairline bg-surface-panel py-3 text-text-muted hover:bg-surface-hover hover:text-text-strong"
    >
      <ChevronsLeft size={16} className="flex-none" />
      <span
        className={cn('size-2 flex-none rounded-full', (working || needsInput) && 'animate-pulse')}
        style={{ background: color }}
      />
      <span
        className={cn(
          'min-h-0 truncate type-meta [writing-mode:vertical-rl]',
          chat?.unread && 'font-semibold text-text-strong',
        )}
      >
        {title}
      </span>
    </button>
  )
}

// MobileChatHome is the Chat tab landing on a phone: a brand header with the
// account avatar, the full-screen chat list, and a FAB that opens the new-chat
// composer. The desktop equivalent is the persistent rail + the greeting.
function MobileChatHome() {
  const navigate = useNavigate()
  return (
    <div className="relative flex h-full flex-col">
      <header className="flex h-14 flex-none items-center gap-2 border-b border-border-hairline px-4">
        <span className="type-heading text-text-strong">Poseidon</span>
        <TridentMark size={17} className="text-accent-live" />
        <div className="flex-1" />
        <AccountSheet />
      </header>
      <ChatList />
      <button
        onClick={() => navigate('/new')}
        aria-label="New chat"
        className="absolute bottom-5 right-5 flex size-14 items-center justify-center rounded-full bg-primary text-primary-foreground shadow-lg active:opacity-90"
      >
        <Plus size={26} />
      </button>
    </div>
  )
}

// NewChatPage hosts the new-chat composer at /new. On mobile it's the FAB
// destination and gets a back header; on desktop the rail stays visible and it
// reads like the index greeting.
export function NewChatPage() {
  const navigate = useNavigate()
  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 flex-none items-center gap-1 border-b border-border-hairline px-3 md:hidden">
        <button
          onClick={() => navigate('/')}
          aria-label="Back"
          className="flex size-9 items-center justify-center rounded-lg text-text-muted active:bg-surface-hover"
        >
          <ChevronLeft size={22} />
        </button>
        <span className="type-heading text-text-strong">New chat</span>
      </header>
      <div className="min-h-0 flex-1">
        <NewChat />
      </div>
    </div>
  )
}
