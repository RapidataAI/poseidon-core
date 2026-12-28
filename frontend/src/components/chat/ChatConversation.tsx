import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { ArrowLeftRight, ArrowUp, ChevronsDown, ChevronsUp, FileText, GitBranchPlus, GitPullRequest, MessageSquare, Plug, RotateCcw, RefreshCw, Square, SquareTerminal, Terminal, TriangleAlert } from 'lucide-react'
import type { Chat, Message, PromptImage, Session, ToolEvent } from '@/api/types'
import { isUnreadHeld, releaseUnread } from '@/lib/unreadHold'
import { useApprovePlan, useChatMessages, useChatTools, useForkChat, useLoadOlderMessages, useRewindChat, useChatStream, useChatRows, useInterrupt, useSetChatRead, useSetEffort, useSetModel, useUser, useWake } from '@/api/hooks'
import { agentInfo, isOwnChat, isWaiting, isWorking, pendingQuestion, undeliveredPrompt, waitingKind, waitingReason, workingSince } from '@/lib/sessions'
import { clockTime, dayKey, dayLabel, formatElapsed } from '@/lib/format'
import { chatTarget, contextTokens, goneNotice, gonePlaceholder, type ChatHostGone } from '@/lib/chat'
import { subtaskTree } from '@/lib/lineage'
import { SMALL_WINDOW, useIsMobile, useMediaQuery } from '@/lib/useMediaQuery'
import { drawerDocks, drawerOpensItself, setContextDrawerOpen, useContextDrawerOpen } from '@/lib/contextDrawer'
import { flash, MESSAGES_SCOPE, useKeyCommand } from '@/lib/keymap'
import { openShareDialog } from '@/lib/shareDialog'
import { cursorAt, cursorStops, lastOnScreen, moveCursor, putCursor } from '@/lib/cursor'
import { useComposerImages } from '@/lib/composerImages'
import { useSlashAutocomplete } from '@/lib/useSlashAutocomplete'
import type { Effort, Harness } from '@/lib/providers'
import { chatEffort, chatModel, contextWindow, effectiveModel, sessionHarness, type ChatAgent } from '@/lib/providers'
import { harnessCaps } from '@/lib/agentCatalog'
import { Avatar } from '@/components/Avatar'
import { Markdown } from '@/components/Markdown'
import { ComposerBox, ComposerTextarea } from '@/components/chat/ComposerBox'
import { ComposerImages } from '@/components/chat/ComposerImages'
import { useCompactAction, useDraft } from '@/components/chat/chatActions'
import { useRouteReady } from '@/telemetry/routeSpans'
import { CursorHint, ModeLine } from '@/components/chat/ModeLine'
import { useTranscriptFind } from '@/components/chat/TranscriptFind'
import { AttachButton } from '@/components/chat/AttachButton'
import { ModelPicker } from '@/components/chat/ModelPicker'
import { ContextMeter } from '@/components/chat/ContextMeter'
import { Lightbox, type GalleryImage } from '@/components/chat/Lightbox'
import { ContextDrawer, ContextBody } from '@/components/chat/ContextDrawer'
import { MediaBody, MediaPanel } from '@/components/chat/MediaPanel'
import { useChatMedia } from '@/components/chat/useChatMedia'
import type { StageTabSpec } from '@/components/chat/StageTabs'
import { TerminalPane } from '@/components/chat/TerminalPane'
import { FloatingBeside, SplitBeside } from '@/components/chat/BesideChat'
import { besideDocks, besideFloating } from '@/lib/besideChat'
import { ActionNote } from '@/components/chat/ActionNote'
import { OOMBanner } from '@/components/chat/OOMBanner'
import { QuestionCard } from '@/components/chat/QuestionCard'
import { UndeliveredCard } from '@/components/chat/UndeliveredCard'
import { SessionOverlayCards } from '@/components/chat/SessionOverlayCards'
import { ChatHeader } from '@/components/chat/ChatHeader'
import { useLayoutParts } from '@/lib/layoutParts'
import { chatAgentEqual } from '@/modules/hookContexts'
import { ChatSlotHooksBridge } from '@/modules/HookIsolation'
import { chatSlot, chatSource, composerSlot, contributors, draftToolSlot, safeCall, stageTabContributions } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { WhatIDid } from '@/components/chat/WhatIDid'
import { turnsOf } from '@/lib/toolEvents'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetTitle } from '@/components/ui/sheet'
import { useChatColumn } from '@/lib/chatWidth'
import { cn } from '@/lib/utils'
import { TridentMark } from '@/components/TridentMark'
import { glideBy } from '@/lib/smoothScroll'
import { ls } from '@/lib/storage'
import type { StartingChat } from '@/lib/startingChats'
import {
  MAX_ATTEMPTS,
  SENT_TTL_MS,
  cancelChat,
  discardEntry,
  enqueueSend,
  markDelivered,
  previewsFor,
  retryEntry,
  useOutbox,
  type OutboxEntry,
} from '@/lib/outbox'
import {
  CHAT_VIEW,
  homeView,
  opensOnTerminal,
  rememberChatView,
  StageControlsProvider,
  TERMINAL_VIEW,
  useRememberedChatView,
} from '@/lib/stage'

// Matches an optimistic echo to a durable message by text + image count.
function echoSig(text: string, imageCount: number): string {
  return text + ' ' + imageCount
}

// Stable fallbacks so effects keyed on `messages`/`toolEvents` don't re-run before load.
const NO_MESSAGES: Message[] = []
const NO_TOOL_EVENTS: ToolEvent[] = []

// Shared between the bubble and the transcript Lightbox gallery so offsets stay aligned.
function messageImageSrcs(message: Message, chatId?: string, previewImages?: string[]): GalleryImage[] {
  if (previewImages && previewImages.length) {
    return previewImages.map((src, i) => ({ src, alt: `attachment ${i + 1}` }))
  }
  return (message.images ?? [])
    .filter((img) => (img.mime ?? '').startsWith('image/'))
    .map((img) => ({
      src: `/api/chats/${chatId}/images/${img.id}`,
      alt: img.filename || 'attachment',
    }))
}

function messageFiles(message: Message, chatId?: string): { href: string; name: string }[] {
  return (message.images ?? [])
    .filter((img) => !(img.mime ?? '').startsWith('image/'))
    .map((img) => ({
      href: `/api/chats/${chatId}/images/${img.id}`,
      name: img.filename || 'attachment',
    }))
}

export function ChatConversation({
  chat,
  session,
  gone,
  sidePane,
  onCollapseSide,
  onSwapSide,
  onCloseSide,
  pinnedToView,
  onTogglePinToView,
}: {
  chat: Chat
  session?: Session
  gone?: ChatHostGone
  // Docked beside the routed chat: no stage of its own (?view= belongs to the routed pane).
  sidePane?: boolean
  onCollapseSide?: () => void
  onSwapSide?: () => void
  onCloseSide?: () => void
  pinnedToView?: boolean
  onTogglePinToView?: () => void
}) {
  const navigate = useNavigate()
  const isMobile = useIsMobile()
  const parts = useLayoutParts()
  const Header = parts.ChatHeader ?? ChatHeader
  const asDocument = parts.transcript === 'document'
  const column = useChatColumn()
  const { data: viewer } = useUser()
  const vessel = chat.vessel
  const sessionKey = chat.sessionKey ?? ''
  const streamable = !!vessel && !gone
  const working = session ? isWorking(session, chat.id) : false
  const waiting = session ? isWaiting(session, chat.id) : false
  const waitReason = session ? waitingReason(session, chat.id) : undefined
  const isPlanReview = session ? waitingKind(session, chat.id) === 'plan' : false
  const question = session ? pendingQuestion(session, chat.id) : undefined
  const lostPrompt = session && !working ? undeliveredPrompt(session, chat.id) : undefined
  const workingTs = session ? workingSince(session, chat.id) : undefined

  const pending = useOutbox(chat.id)
  const undelivered = pending.some((p) => p.status === 'queued' || p.status === 'sending')
  const unsent = pending.some((p) => p.status === 'failed')
  const sentLatestAt = pending.reduce((max, p) => (p.status === 'sent' ? Math.max(max, p.sentAt ?? p.createdAt) : max), 0)
  const [expiredSentAt, setExpiredSentAt] = useState(0)
  useEffect(() => {
    if (!sentLatestAt) return
    const remaining = Math.max(0, sentLatestAt + SENT_TTL_MS - Date.now())
    const id = setTimeout(() => setExpiredSentAt(sentLatestAt), remaining)
    return () => clearTimeout(id)
  }, [sentLatestAt])
  const awaitingEcho = undelivered || (sentLatestAt > 0 && expiredSentAt < sentLatestAt)

  const [streamState, setStreamState] = useState({ streaming: false, statusActive: false })
  const onStreamStateChange = useCallback((next: { streaming: boolean; statusActive: boolean }) => {
    setStreamState((prev) =>
      prev.streaming === next.streaming && prev.statusActive === next.statusActive ? prev : next,
    )
  }, [])

  const { data: transcript } = useChatMessages(chat.id, {
    busy: !gone && (working || streamState.streaming || awaitingEcho),
  })
  useRouteReady('/chat/:id', !sidePane && transcript !== undefined)
  const messages = transcript?.items ?? NO_MESSAGES
  const lastMetered = messages.findLast((m) => m.usage)
  const contextFill = lastMetered ? contextTokens(lastMetered) : 0
  const { data: toolEvents = NO_TOOL_EVENTS } = useChatTools(chat.id, { busy: working })
  // Each turn's tool calls, keyed by the transcript index they follow.
  const callsAfter = useMemo(() => new Map(turnsOf(messages, toolEvents).map((t) => [t.after, t.events])), [messages, toolEvents])
  const hasOlder = !!transcript?.hasOlder
  const { loadOlder, loadingOlder } = useLoadOlderMessages(chat.id)
  const [turn, setTurn] = useState<{ start: number; end: number | null } | null>(null)
  const onStreamIdle = () => setTurn((t) => (t && t.end == null ? { ...t, end: Date.now() } : t))

  const shared =
    !!chat.ownerEmail ||
    messages.some(
      (m) =>
        m.role === 'user' &&
        !!m.authorEmail &&
        !!viewer?.email &&
        m.authorEmail.toLowerCase() !== viewer.email.toLowerCase(),
    )
  const wake = useWake()
  const interrupt = useInterrupt()

  const { mutate: setChatRead } = useSetChatRead()
  // Prevents a failed read mutation (e.g. 403) from re-firing on every refetch.
  const readTried = useRef<string | null>(null)
  useEffect(() => {
    if (!chat.unread) {
      readTried.current = null
      return
    }
    if (isUnreadHeld(chat.id) || readTried.current === chat.id) return
    readTried.current = chat.id
    setChatRead({ chatId: chat.id, read: true })
  }, [chat.unread, chat.id, setChatRead])
  useEffect(() => () => releaseUnread(chat.id), [chat.id])

  // Narrow panes use a per-chat ephemeral sheet so a remembered open state won't cover other chats.
  const rootRef = useRef<HTMLDivElement>(null)
  const [stageWidth, setStageWidth] = useState(0)
  useLayoutEffect(() => {
    const el = rootRef.current
    if (!el) return
    const measure = () => setStageWidth(el.getBoundingClientRect().width)
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    observer.observe(el)
    return () => observer.disconnect()
  }, [])
  const docked = !isMobile && drawerDocks(stageWidth)
  const drawerPref = useContextDrawerOpen()
  const [sheetOpen, setSheetOpen] = useState(false)
  const [sheetDocked, setSheetDocked] = useState(docked)
  if (sheetDocked !== docked) {
    setSheetDocked(docked)
    setSheetOpen(false)
  }
  const drawerOpen = docked ? (drawerPref ?? (!!parts.drawer?.defaultOpen && drawerOpensItself(stageWidth))) : sheetOpen
  const setDrawerOpen = docked ? setContextDrawerOpen : setSheetOpen
  const drawerBeside = !!parts.drawer?.fullHeight
  const DrawerBody = parts.drawer?.Body ?? ContextBody
  // The media panel takes the details panel's place while it is open, docked or as a sheet.
  const [mediaOpen, setMediaOpen] = useState(false)
  // The sheet steps aside while its viewer is up and comes back when the viewer closes.
  const [sheetViewer, setSheetViewer] = useState<{ images: GalleryImage[]; index: number } | null>(null)
  const [lightbox, setLightbox] = useState<number | null>(null)
  const [openEventRuns, setOpenEventRuns] = useState<ReadonlySet<number>>(new Set())
  const scrollRef = useRef<HTMLDivElement>(null)
  const contentRef = useRef<HTMLDivElement>(null)
  const atBottomRef = useRef(true)
  // Distance from the bottom captured just before an older page lands, consumed
  // by the layout effect that restores it.
  const olderAnchorRef = useRef<number | null>(null)

  // --- Stage: Chat | the modules' tabs | Terminal ---------------------------
  // A docked side pane has no stage: its ?view= would be the routed pane's.
  const [searchParams, setSearchParams] = useSearchParams()
  const allChats = useChatRows()
  const subtasks = useMemo(() => subtaskTree(chat, allChats), [chat, allChats])
  const slotProps = useMemo(
    () => ({ chat, session, sessionKey, gone, subtasks }),
    [chat, session, sessionKey, gone, subtasks],
  )
  const [goneActions, setGoneActions] = useState<Record<string, string | undefined>>({})
  const [goneAgents, setGoneAgents] = useState<Record<string, ChatAgent | undefined>>({})
  const onGoneAction = useCallback((id: string, action: string | undefined) => {
    setGoneActions((prev) => (prev[id] === action ? prev : { ...prev, [id]: action }))
  }, [])
  const onGoneAgent = useCallback((id: string, next: ChatAgent | undefined) => {
    setGoneAgents((prev) => (chatAgentEqual(prev[id], next) ? prev : { ...prev, [id]: next }))
  }, [])
  const [tabShows, setTabShows] = useState<Record<string, boolean>>({})
  const onTabShows = useCallback((id: string, shows: boolean) => {
    setTabShows((prev) => (!!prev[id] === shows ? prev : { ...prev, [id]: shows }))
  }, [])
  const goneAction = contributors()
    .map((c) => goneActions[c.id])
    .find((v) => v !== undefined)
  const agent = gone
    ? contributors()
        .map((c) => goneAgents[c.id])
        .find((v) => v !== undefined)
    : session
  const qc = useQueryClient()
  const hasTerminal = !sidePane && !gone && !chat.viewOnly && session?.mode === 'cli' && !!session.url
  const moduleTabs = sidePane
    ? []
    : stageTabContributions().filter((t) =>
        t.useShows ? !!tabShows[t.id] : safeCall(t.id, 'stageTabs.shows', () => !!t.shows?.(slotProps), false),
      )
  const tabs: StageTabSpec[] = [
    { id: CHAT_VIEW, label: 'Chat', Icon: MessageSquare },
    ...moduleTabs.map(({ id, label, Icon, Badge, prefetch }) => ({
      id,
      label,
      Icon,
      badge: Badge && (
        <SlotBoundary moduleId={id} slot="StageTabBadge" resetKey={chat.id}>
          <Badge {...slotProps} />
        </SlotBoundary>
      ),
      onIntent: prefetch && (() => safeCall(id, 'stageTabs.prefetch', () => prefetch(slotProps, qc), undefined)),
    })),
    ...(hasTerminal ? [{ id: TERMINAL_VIEW, label: 'Terminal', Icon: SquareTerminal }] : []),
  ]
  const terminalFirst = opensOnTerminal.use()
  const home = homeView(hasTerminal, terminalFirst)
  const savedView = useRememberedChatView(chat.id)
  const asked = sidePane ? null : searchParams.get('view')
  const [settledChat, setSettledChat] = useState<string | null>(null)
  const settled = settledChat === chat.id
  // Keep entry unsettled while session is still fetching so opensOnTerminal cannot drop a saved view.
  const homeResolved = !terminalFirst || hasTerminal || !!gone || !!chat.viewOnly || !vessel || session !== undefined
  if (!settled && !sidePane && (asked !== null || !savedView || (savedView === home && homeResolved))) {
    setSettledChat(chat.id)
  }
  const restoreView =
    !sidePane && !settled && asked === null && savedView && savedView !== home && tabs.some((t) => t.id === savedView)
      ? savedView
      : null
  const view = asked !== null && tabs.some((t) => t.id === asked) ? asked : (restoreView ?? home)

  useEffect(() => {
    if (!restoreView) return
    setSearchParams(
      (prev) => {
        if (prev.get('view') === restoreView) return prev
        const next = new URLSearchParams(prev)
        next.set('view', restoreView)
        return next
      },
      { replace: true },
    )
  }, [restoreView, setSearchParams])

  const besideTabs = isMobile ? [] : moduleTabs.filter((t) => t.beside)
  const canDock = besideDocks(stageWidth - (docked && (drawerOpen || mediaOpen) ? 300 : 0))
  const floating = besideFloating.use() || !canDock
  const beside = besideTabs.length > 0 && view === CHAT_VIEW ? (floating ? 'float' : 'split') : null

  const [announce, setAnnounce] = useState('')
  const openView = useCallback(
    (v: string, params?: Record<string, string>) => {
      setSettledChat(chat.id)
      rememberChatView(chat.id, v, home)
      setSearchParams((prev) => {
        const next = new URLSearchParams(prev)
        if (v === home) next.delete('view')
        else next.set('view', v)
        for (const [k, val] of Object.entries(params ?? {})) {
          if (val) next.set(k, val)
          else next.delete(k)
        }
        return next
      })
      setAnnounce(`${tabs.find((t) => t.id === v)?.label ?? 'Chat'} view`)
    },
    // tabs is rebuilt every render; only its labels are read here.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [chat.id, setSearchParams, home],
  )
  // send is declared further down; the stage reaches it through a ref so its controls stay stable.
  const sendRef = useRef<(text: string) => void>(undefined)
  const canSend = !!vessel && !gone && !chat.viewOnly
  const stageControls = useMemo(
    () => (sidePane ? null : { open: openView, send: canSend ? (text: string) => sendRef.current?.(text) : undefined }),
    [sidePane, openView, canSend],
  )
  // Each tab is a history entry, so re-picking the shown one must not add another.
  const showView = (v: string) => {
    if (v !== view) openView(v)
  }
  const cycleView = (by: 1 | -1) => {
    const at = tabs.findIndex((t) => t.id === view)
    openView(tabs[(at + by + tabs.length) % tabs.length].id)
  }
  useKeyCommand('stage.next', () => cycleView(1), !sidePane && tabs.length > 1)
  useKeyCommand('stage.prev', () => cycleView(-1), !sidePane && tabs.length > 1)
  useKeyCommand(
    'stage.open',
    (id) => {
      if (tabs.some((t) => t.id === id)) showView(String(id))
      else flash('This chat has no such tab')
    },
    !sidePane,
  )

  // Transcript keys reach only the routed chat, and only while its transcript shows.
  const keys = !sidePane && view === CHAT_VIEW
  const scroll = (pages: number) => {
    const el = scrollRef.current
    if (el) glideBy(el, pages * el.clientHeight)
  }
  useKeyCommand('transcript.halfDown', () => scroll(0.5), keys)
  useKeyCommand('transcript.halfUp', () => scroll(-0.5), keys)
  useKeyCommand('transcript.pageDown', () => scroll(1), keys)
  useKeyCommand('transcript.pageUp', () => scroll(-1), keys)

  // A view stays mounted once opened, so the terminal keeps its session and a diff its scroll.
  const [opened, setOpened] = useState<ReadonlySet<string>>(() => new Set([view]))
  if (!opened.has(view)) setOpened(new Set(opened).add(view))

  // Waiting-on-user is excluded so the timer pauses while the human is the bottleneck.
  const active = (working && !waiting) || streamState.streaming || streamState.statusActive
  const sawActiveRef = useRef(false)

  useEffect(() => {
    if (active) sawActiveRef.current = true
    setTurn((t) => {
      if (active && (!t || t.end != null)) {
        const startMs = workingTs ? new Date(workingTs).getTime() : Date.now()
        return { start: Number.isNaN(startMs) ? Date.now() : startMs, end: null }
      }
      if (t && t.end == null && sawActiveRef.current && !active) return { ...t, end: Date.now() }
      return t
    })
  }, [active, workingTs])

  // Only match persisted twins after the echo's sinceSeq so re-sending identical text still echoes.
  useEffect(() => {
    if (pending.length === 0) return
    const delivered = pending.filter((p) =>
      messages.some(
        (m) =>
          m.role === 'user' &&
          !m.origin &&
          m.seq > p.sinceSeq &&
          echoSig(m.text, m.images?.length ?? 0) === echoSig(p.text, p.images.length),
      ),
    )
    if (delivered.length) markDelivered(delivered.map((p) => p.id))
  }, [messages, pending])

  // Clear the eager timer if a send failed before the agent ever became active.
  useEffect(() => {
    if (unsent && !undelivered && !sawActiveRef.current) setTurn(null)
  }, [unsent, undelivered])

  useEffect(() => {
    const el = scrollRef.current
    if (el && atBottomRef.current) el.scrollTop = el.scrollHeight
  }, [messages, pending])

  useEffect(() => {
    const el = scrollRef.current
    const content = contentRef.current
    if (!el || !content || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(() => {
      if (atBottomRef.current) el.scrollTop = el.scrollHeight
    })
    observer.observe(content)
    return () => observer.disconnect()
  }, [])

  // Pin distance from bottom before paint when prepending older pages so scroll doesn't jump.
  useLayoutEffect(() => {
    const el = scrollRef.current
    const anchor = olderAnchorRef.current
    if (!el || anchor == null) return
    olderAnchorRef.current = null
    el.scrollTop = el.scrollHeight - anchor
  }, [messages])

  const onScroll = () => {
    const el = scrollRef.current
    if (!el) return
    atBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 120
    if (el.scrollTop < 400 && hasOlder && !loadingOlder) {
      olderAnchorRef.current = el.scrollHeight - el.scrollTop
      loadOlder()
    }
  }

  const send = (text: string, images: PromptImage[], previews: string[]) => {
    if (!vessel || gone) return
    enqueueSend({
      chatId: chat.id,
      vessel,
      text,
      images,
      previews,
      // Seed below seq 1 so the first message in an empty transcript matches its twin.
      sinceSeq: messages.reduce((max, m) => Math.max(max, m.seq), -1),
    })
    atBottomRef.current = true
    sawActiveRef.current = false
    setTurn({ start: Date.now(), end: null })
    if (session?.phase === 'Sleeping') wake.mutate(vessel)
  }

  useEffect(() => {
    sendRef.current = (text: string) => send(text, [], [])
  })

  // Cancel locally queued outbox entries too so they don't arrive after the abort.
  const onInterrupt = () => {
    if (!vessel) return
    interrupt.mutate({ vessel, ...chatTarget(chat) })
    cancelChat(chat.id)
    setTurn((t) => (t && t.end == null ? { ...t, end: Date.now() } : t))
  }

  // An extra chat's session.summary is its host vessel's label, not this chat's.
  const title = chat.title || (isOwnChat(chat, session) ? session?.summary : undefined) || chat.preview || vessel || 'Chat'
  const canRetitle = !chat.ownerEmail && !!vessel && !gone
  const forkChat = useForkChat()
  // A payload without caps (an optimistic create, a record-only card) keeps the vessel's last known ones.
  const [known, setKnown] = useState<{ vessel?: string; caps?: Session['caps'] }>({})
  const fresh = session?.caps
  if (fresh && (known.vessel !== vessel || known.caps?.fork !== fresh.fork || known.caps?.rewind !== fresh.rewind))
    setKnown({ vessel, caps: fresh })
  const caps = fresh ?? (known.vessel === vessel ? known.caps : undefined)
  const canAct = !!vessel && !gone && !chat.viewOnly
  const canFork = canAct && !!caps?.fork
  const canRewind = canAct && !!caps?.rewind
  const rewindChat = useRewindChat()
  const [prefill, setPrefill] = useState<{ text: string; n: number }>()
  const onRetry = (m: Message) => {
    if (rewindChat.isPending) return
    if (
      !confirm(
        'Retry from this message? It and everything after it are removed, and the agent forgets them. ' +
          'Files the agent changed since are NOT rolled back.',
      )
    )
      return
    rewindChat.mutate(
      { chatId: chat.id, seq: m.seq },
      { onSuccess: () => setPrefill((p) => ({ text: m.text, n: (p?.n ?? 0) + 1 })) },
    )
  }
  const onFork = (fromSeq?: number) => {
    if (forkChat.isPending) return
    forkChat.mutate(
      { chatId: chat.id, fromSeq },
      { onSuccess: (res) => navigate(`/chat/${encodeURIComponent(res.sessionKey || res.id)}`) },
    )
  }

  // The message cursor (lib/cursor): focus on a message or a "What I did" in the transcript.
  const onScroller = (fn: (el: HTMLDivElement) => boolean | void) => (scrollRef.current ? fn(scrollRef.current) : false)
  const cursorMessage = () => {
    const stop = scrollRef.current && cursorAt(scrollRef.current)
    return stop?.dataset.seq ? messages.find((m) => String(m.seq) === stop.dataset.seq) : undefined
  }
  const toLatest = () => onScroller((el) => putCursor(el, cursorStops(el).at(-1)))
  useKeyCommand('messages.enter', () => onScroller((el) => !!cursorAt(el) || putCursor(el, lastOnScreen(el))), keys)
  useKeyCommand('messages.next', () => onScroller((el) => moveCursor(el, 1)), keys)
  useKeyCommand('messages.prev', () => onScroller((el) => moveCursor(el, -1)), keys)
  useKeyCommand('messages.first', () => onScroller((el) => putCursor(el, cursorStops(el)[0])), keys)
  useKeyCommand('messages.last', toLatest, keys)
  const find = useTranscriptFind(scrollRef, messages, keys)
  const media = useChatMedia({ chatId: chat.id, messages, scrollRef, shown: view === CHAT_VIEW, hasOlder, loadingOlder, loadOlder }, mediaOpen)
  const showMedia = mediaOpen || media.items.length > 0 || hasOlder
  const showInChat = (item: Parameters<typeof media.showInChat>[0]) => {
    if (view !== CHAT_VIEW) showView(CHAT_VIEW)
    if (!docked) setMediaOpen(false)
    media.showInChat(item)
  }
  const mediaProps = { items: media.items, loading: media.loading, onShowInChat: showInChat }
  useKeyCommand('chat.media', () => setMediaOpen((open) => !open), !sidePane)
  useKeyCommand('chat.share', () => openShareDialog(chat.id), !sidePane)
  useKeyCommand(
    'messages.leave',
    () =>
      onScroller((el) => {
        if (find.clear()) return
        const stop = cursorAt(el)
        if (!stop) return false
        stop.blur()
      }),
    keys,
  )
  useKeyCommand(
    'composer.leave',
    () =>
      onScroller((el) => {
        const stop = cursorAt(el)
        if (!stop || document.activeElement === stop) return false
        stop.focus({ preventScroll: true })
      }),
    keys,
  )
  useKeyCommand(
    'copy',
    () => {
      const m = cursorMessage()
      if (!m) return false
      void navigator.clipboard?.writeText(m.text).then(() => flash('Copied the message'))
    },
    keys,
  )
  useKeyCommand(
    'message.quote',
    () => {
      const m = cursorMessage()
      if (!m || !vessel || gone) return false
      const draft = ls.get(`draft.${chat.id}`) ?? ''
      setPrefill((p) => ({ text: quote(m.text) + draft, n: (p?.n ?? 0) + 1 }))
    },
    keys,
  )
  useKeyCommand(
    'message.edit',
    () => {
      const m = cursorMessage()
      if (!m) return false
      if (canRewind && m.role === 'user' && !m.origin && m.seq >= 0 && !working) onRetry(m)
      else flash(m.role === 'user' ? 'This message can’t be edited right now' : 'Only your own messages can be edited')
    },
    keys,
  )

  // Flatten all transcript images into one Lightbox gallery so ←/→ pages across bubbles.
  const gallery: GalleryImage[] = []
  const messageOffsets = messages.map((m) => {
    const start = gallery.length
    gallery.push(...messageImageSrcs(m, chat.id))
    return start
  })
  const pendingOffsets = pending.map((p) => {
    const start = gallery.length
    gallery.push(...messageImageSrcs({ role: 'user', text: p.text, seq: -1 }, chat.id, previewsFor(p.id)))
    return start
  })

  const eventRuns = vcsEventRuns(messages)

  return (
    <StageControlsProvider value={stageControls}>
      <div ref={rootRef} className="flex h-full min-w-0 flex-1">
      <div data-part="conversation" className="flex h-full min-w-0 flex-1 flex-col">
        <Header
          chat={chat}
          session={session}
          agent={agent}
          sessionKey={sessionKey}
          title={title}
          canRetitle={canRetitle}
          isMobile={isMobile}
          onBack={() => navigate('/')}
          stage={tabs.length > 1 ? { tabs, view, onChange: showView } : undefined}
          fork={canFork ? { onFork: () => onFork(), pending: forkChat.isPending } : undefined}
          pinToView={
            onTogglePinToView
              ? {
                  pinned: !!pinnedToView,
                  onToggle: () => {
                    onTogglePinToView()
                    setAnnounce(pinnedToView ? 'Chat unpinned from the split view' : 'Chat pinned to the split view')
                  },
                }
              : undefined
          }
          drawer={{
            open: drawerOpen && !mediaOpen,
            onToggle: () => {
              if (mediaOpen) setMediaOpen(false)
              setDrawerOpen(mediaOpen || !drawerOpen)
            },
          }}
          media={showMedia ? { open: mediaOpen, onToggle: () => setMediaOpen(!mediaOpen) } : undefined}
          side={sidePane ? { onCollapse: onCollapseSide, onSwap: onSwapSide, onClose: onCloseSide } : undefined}
        />

        {/* Announce a view change to screen readers (WCAG 4.1.3). */}
        <div aria-live="polite" className="sr-only">
          {announce}
        </div>

        {chatSlot('ChatOverlay').map(({ id, Component }) => (
          <SlotBoundary key={id} moduleId={id} slot="ChatOverlay" resetKey={chat.id}>
            <Component {...slotProps} />
          </SlotBoundary>
        ))}

        <div className="flex min-h-0 flex-1">
          {/* Hidden, never unmounted, behind another view, so the transcript and the draft survive. */}
          <div className={cn('relative flex min-w-0 flex-1 flex-col', view !== CHAT_VIEW && 'hidden')}>
            {find.bar}
            {beside === 'float' && <FloatingBeside tabs={besideTabs} slot={slotProps} canDock={canDock} />}

            <div
              ref={scrollRef}
              onScroll={onScroll}
              data-part="transcript"
              data-keyscope={MESSAGES_SCOPE}
              data-zoom-area
              className="scroll @container min-h-0 flex-1 overflow-y-auto overflow-x-hidden py-6"
            >
          <div ref={contentRef} className={cn('mx-auto flex flex-col gap-6 px-4 md:px-7', column)}>
            {messages.length === 0 && !streamState.streaming && pending.length === 0 && !turn && (
              <p className="py-10 text-center type-body text-text-faint">No messages yet — say hello.</p>
            )}
            {/* Scrolling to the top loads the next page on its own; the button is
                the fallback for a viewport too short to produce a scroll event. */}
            {hasOlder && (
              <div className="flex justify-center">
                {loadingOlder ? (
                  <span className="type-meta text-text-faint">Loading earlier messages…</span>
                ) : (
                  <button
                    type="button"
                    onClick={loadOlder}
                    className="type-meta text-text-faint underline-offset-4 hover:underline"
                  >
                    Load earlier messages
                  </button>
                )}
              </div>
            )}
            {messages.map((m, i) => {
              const curKey = dayKey(m.createdAt)
              const showDivider = curKey !== '' && curKey !== dayKey(messages[i - 1]?.createdAt)
              const run = eventRuns[i]
              const runOpen = run !== undefined && openEventRuns.has(messages[run.start].seq)
              if (run && !runOpen && i !== run.end) {
                return showDivider ? <DayDivider key={m.seq} iso={m.createdAt} /> : null
              }
              return (
                <div key={m.seq} className="contents">
                  {showDivider && <DayDivider iso={m.createdAt} />}
                  {run && i === run.end && !runOpen && (
                    <button
                      type="button"
                      onClick={() => setOpenEventRuns((prev) => new Set(prev).add(messages[run.start].seq))}
                      className="-mb-4 ml-6 self-start type-meta text-text-faint underline-offset-4 hover:underline"
                    >
                      {run.end - run.start} earlier VCS {run.end - run.start === 1 ? 'event' : 'events'}
                    </button>
                  )}
                  {/* Beside the bubble, not in it: the action belongs to the row
                      whichever of MessageBubble's shapes it renders. */}
                  <div
                    data-cursor="message"
                    data-seq={m.seq}
                    tabIndex={-1}
                    className="group/msg relative rounded-xl outline-none focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:ring-offset-4 focus-visible:ring-offset-surface-app md:-mr-10 md:pr-10"
                  >
                    <CursorHint message={m} />
                    <MessageBubble
                      message={m}
                      chatId={chat.id}
                      viewerEmail={viewer?.email}
                      shared={shared}
                      harness={sessionHarness(agent)}
                      imageStartIndex={messageOffsets[i]}
                      onImageClick={setLightbox}
                    />
                    {canRewind && m.role === 'user' && !m.origin && m.seq >= 0 && (
                      <button
                        onClick={() => onRetry(m)}
                        disabled={rewindChat.isPending || working}
                        aria-label="Retry from this message"
                        title={working ? 'Wait for the agent to finish, or stop it, to retry' : 'Retry — rewind the chat to here and edit this message'}
                        className="absolute top-0 right-0 hidden rounded-md bg-surface p-1.5 text-text-muted shadow-sm ring-1 ring-border-hairline hover:text-text-strong focus-visible:block disabled:opacity-50 group-hover/msg:block"
                      >
                        <RotateCcw size={14} />
                      </button>
                    )}
                    {canFork && m.role === 'assistant' && m.forkable && (
                      <button
                        onClick={() => onFork(m.seq)}
                        disabled={forkChat.isPending}
                        aria-label="Fork from this message"
                        title="Fork from here — a new chat in this session that ends at this message"
                        className="absolute top-0 right-0 hidden rounded-md bg-surface p-1.5 text-text-muted shadow-sm ring-1 ring-border-hairline hover:text-text-strong focus-visible:block disabled:opacity-50 group-hover/msg:block"
                      >
                        <GitBranchPlus size={14} />
                      </button>
                    )}
                  </div>
                  {callsAfter.has(i) && (
                    <DocGutter>
                      <WhatIDid chatId={chat.id} events={callsAfter.get(i)!} live={working && i === messages.length - 1} />
                    </DocGutter>
                  )}
                </div>
              )
            })}
            {pending.map((p, i) => (
              <PendingBubble
                key={`pending-${p.id}`}
                entry={p}
                chatId={chat.id}
                imageStartIndex={pendingOffsets[i]}
                onImageClick={setLightbox}
              />
            ))}
            <LiveStreamTail
              chatId={chat.id}
              streamable={streamable}
              harness={sessionHarness(agent)}
              turn={turn}
              waiting={waiting}
              onIdle={onStreamIdle}
              onStateChange={onStreamStateChange}
            >
              {chatSlot('ChatCard').map(({ id, Component }) => (
                <DocGutter key={id}>
                  <SlotBoundary moduleId={id} slot="ChatCard" resetKey={chat.id}>
                    <Component {...slotProps} />
                  </SlotBoundary>
                </DocGutter>
              ))}
              <ChatSlotHooksBridge props={slotProps} onAction={onGoneAction} onAgent={onGoneAgent} onTabShows={onTabShows} />
            </LiveStreamTail>
            {/* A review parked for approval renders before the generic waiting
                affordances: unlike `waiting` it stays actionable after the pod sleeps. */}
            <DocGutter>
              <SessionOverlayCards session={session} chatId={chat.id} sessionKey={sessionKey} />
            </DocGutter>
            {question && session ? (
              <DocGutter>
                <QuestionCard session={session} chat={chat} question={question} />
              </DocGutter>
            ) : lostPrompt && vessel && !gone && !chat.viewOnly ? (
              <DocGutter>
                <UndeliveredCard
                  vessel={vessel}
                  chat={chat}
                  prompt={lostPrompt}
                  onEdit={(text) => setPrefill((p) => ({ text, n: (p?.n ?? 0) + 1 }))}
                />
              </DocGutter>
            ) : (
              waiting &&
              !streamState.streaming &&
              (isPlanReview && session ? (
                <DocGutter>
                  <PlanReviewCard vessel={session.name} chat={chat} plan={waitReason} />
                </DocGutter>
              ) : (
                <div className={cn('flex w-full flex-col gap-2 pt-1', asDocument ? 'items-start pl-7 max-sm:pl-0' : 'items-center')}>
                  <span className="inline-flex items-center gap-2 rounded-full border border-status-waiting/30 bg-status-waiting/10 px-3.5 py-1.5 type-ui font-medium text-status-waiting">
                    <span className="size-2 animate-pulse rounded-full bg-status-waiting" />
                    Awaiting your input
                  </span>
                  {waitReason && (
                    <div className="max-w-[80%] rounded-xl border border-status-waiting/25 bg-status-waiting/5 px-4 py-2.5 text-left">
                      <Markdown>{waitReason}</Markdown>
                    </div>
                  )}
                  <p className="type-meta text-text-faint">
                    The agent is blocked on you — reply here, or open the terminal to answer it directly.
                  </p>
                </div>
              ))
            )}
          </div>
        </div>

        {!gone && <OOMBanner session={session} />}
        {gone && (
          <div className="flex-none px-4 md:px-5">
            <div className={cn('mx-auto rounded-lg border border-border-hairline bg-surface-hover px-3.5 py-2.5 type-ui text-text-muted', column)}>
              {goneNotice(gone, goneAction)}
            </div>
          </div>
        )}
        <Composer
          contextFill={contextFill}
          contextBaseline={transcript?.contextBaseline}
          onSend={send}
          disabled={!canSend}
          gone={gone}
          goneAction={goneAction}
          chat={chat}
          session={session}
          agent={agent}
          chatId={chat.id}
          running={!!turn && turn.end == null}
          prefill={prefill}
          keys={keys}
          onLeave={toLatest}
              onInterrupt={onInterrupt}
              interrupting={interrupt.isPending}
            />
          </div>

          {beside === 'split' && <SplitBeside tabs={besideTabs} slot={slotProps} />}
          {hasTerminal && opened.has(TERMINAL_VIEW) && (
            <TerminalPane
              chat={chat}
              session={session}
              shown={view === TERMINAL_VIEW}
              className={cn('min-w-0 flex-1', view !== TERMINAL_VIEW && 'hidden')}
            />
          )}
          {moduleTabs
            .filter((t) => opened.has(t.id))
            .map(({ id, label, Body }) => (
              <section key={id} aria-label={label} className={cn('flex min-w-0 flex-1 flex-col', view !== id && 'hidden')}>
                <SlotBoundary moduleId={id} slot="StageTabBody" resetKey={chat.id}>
                  <Body {...slotProps} />
                </SlotBoundary>
              </section>
            ))}

          {/* Docked: the context panel sits at the far right of the stage. */}
          {docked && mediaOpen && !drawerBeside && <MediaPanel {...mediaProps} onClose={() => setMediaOpen(false)} />}
          {docked && drawerOpen && !mediaOpen && !drawerBeside && (
            <ContextDrawer chat={chat} session={session} gone={gone} onClose={() => setDrawerOpen(false)} />
          )}
        </div>

        {!docked && (
          <Sheet open={mediaOpen && !sheetViewer} onOpenChange={setMediaOpen}>
            <SheetContent side={isMobile ? 'bottom' : 'right'} className="gap-0 p-0 sm:max-w-[340px]">
              {isMobile && <div className="mx-auto mt-2 h-1 w-9 flex-none rounded-full bg-border-strong" />}
              <SheetTitle className="px-5 pb-1 pt-3 type-title">In this chat</SheetTitle>
              <div className="scroll min-h-0 flex-1 overflow-y-auto">
                <MediaBody
                  {...mediaProps}
                  onView={(images, index) => setSheetViewer({ images, index })}
                />
              </div>
            </SheetContent>
          </Sheet>
        )}
        {!docked && (
          <Sheet open={drawerOpen && !mediaOpen} onOpenChange={setDrawerOpen}>
            <SheetContent side={isMobile ? 'bottom' : 'right'} className="gap-0 p-0 sm:max-w-[340px]">
              {isMobile && <div className="mx-auto mt-2 h-1 w-9 flex-none rounded-full bg-border-strong" />}
              <SheetTitle className="px-5 pb-1 pt-3 type-title">{parts.drawer?.title ?? 'Context'}</SheetTitle>
              <div className={cn('scroll min-h-0 flex-1 overflow-y-auto type-ui', !parts.drawer?.Body && 'space-y-5 p-5 pt-2')}>
                <DrawerBody chat={chat} session={session} gone={gone} />
              </div>
            </SheetContent>
          </Sheet>
        )}

        <Lightbox
          images={gallery}
          index={lightbox}
          onIndexChange={setLightbox}
          onClose={() => setLightbox(null)}
        />
        <Lightbox
          images={sheetViewer?.images ?? []}
          index={sheetViewer?.index ?? null}
          onIndexChange={(index) => setSheetViewer((v) => (v ? { ...v, index } : v))}
          onClose={() => setSheetViewer(null)}
        />
      </div>
      {docked && mediaOpen && drawerBeside && <MediaPanel {...mediaProps} fullHeight onClose={() => setMediaOpen(false)} />}
      {docked && drawerOpen && !mediaOpen && drawerBeside && (
        <ContextDrawer chat={chat} session={session} gone={gone} onClose={() => setDrawerOpen(false)} />
      )}
      </div>
    </StageControlsProvider>
  )
}

// StartingConversation is a chat the composer sent while the gateway still creates its vessel:
// the prompt shows at once, and the page moves to the real chat, or back to the composer.
export function StartingConversation({ start }: { start: StartingChat }) {
  const navigate = useNavigate()
  const isMobile = useIsMobile()
  const Header = useLayoutParts().ChatHeader ?? ChatHeader
  const column = useChatColumn()
  useEffect(() => {
    if (start.status === 'started') navigate(start.routeId ? `/chat/${start.routeId}` : '/', { replace: true })
    else if (start.status === 'failed') navigate(isMobile ? '/new' : '/', { replace: true })
  }, [start.status, start.routeId, isMobile, navigate])
  // No row exists yet, and the empty id keeps every per-chat query disabled.
  const chat: Chat = { id: '', source: 'dashboard', preview: start.prompt, createdAt: new Date(start.startedAt).toISOString() }
  const previews = start.staged.flatMap((im) => (im.previewUrl ? [im.previewUrl] : []))
  return (
    <div className="flex h-full min-w-0 flex-1 flex-col">
      <Header
        chat={chat}
        sessionKey=""
        title={start.prompt || 'New chat'}
        canRetitle={false}
        isMobile={isMobile}
        onBack={() => navigate('/')}
        drawer={{ open: false, onToggle: () => {} }}
      />
      <div data-zoom-area className="scroll min-h-0 flex-1 overflow-y-auto overflow-x-hidden py-6">
        <div className={cn('mx-auto flex flex-col gap-6 px-4 md:px-7', column)}>
          <MessageBubble
            message={{ role: 'user', text: start.prompt, seq: -1 }}
            previewImages={previews}
            stagedFiles={previews.length ? undefined : start.staged.map((im) => ({ id: im.id ?? '', filename: im.filename, mime: im.mime }))}
          />
          <DocGutter>
            <ActivityStrip streaming={false} label="Starting your vessel" startMs={start.startedAt} endMs={null} />
          </DocGutter>
        </div>
      </div>
      <Composer contextFill={0} onSend={() => {}} disabled placeholder="You can reply once the vessel has started" chat={chat} chatId={start.id} />
    </div>
  )
}

const QUOTE_CHARS = 400

// quote opens a reply with a message as a Markdown quote, cut to its first QUOTE_CHARS.
function quote(text: string): string {
  const cut = text.length > QUOTE_CHARS ? `${text.slice(0, QUOTE_CHARS).trimEnd()}…` : text
  return `${cut
    .split('\n')
    .map((line) => `> ${line}`)
    .join('\n')}\n\n`
}

// DocGutter sets what the agent produced under its byline when the transcript reads as a document,
// so every block shares the reply's left edge and width; in bubbles it adds nothing.
function DocGutter({ children }: { children: React.ReactNode }) {
  if (useLayoutParts().transcript !== 'document') return <>{children}</>
  return <div className="flex flex-col gap-3 pl-7 empty:hidden max-sm:pl-0 [&>*]:mx-0! [&>*]:max-w-none!">{children}</div>
}

function PlanReviewCard({
  vessel,
  chat,
  plan,
}: {
  vessel: string
  chat: { id: string; sessionKey?: string }
  plan?: string
}) {
  const approve = useApprovePlan()
  const done = approve.isSuccess
  return (
    <div className="mx-auto w-full max-w-[80%] rounded-xl border border-status-waiting/30 bg-status-waiting/5 p-4">
      <div className="mb-2 flex items-center gap-2 type-label text-status-waiting">
        <span className="size-2 animate-pulse rounded-full bg-status-waiting" />
        Plan ready for review
      </div>
      {plan && (
        <div className="rounded-lg border border-border-hairline bg-surface-card px-4 py-3">
          <Markdown>{plan}</Markdown>
        </div>
      )}
      <div className="mt-3 flex items-center gap-3">
        <Button
          size="sm"
          disabled={approve.isPending || done}
          onClick={() => approve.mutate({ vessel, ...chatTarget(chat) })}
        >
          {done ? 'Approved' : approve.isPending ? 'Approving…' : 'Approve plan'}
        </Button>
        {approve.isError && (
          <span className="type-meta text-status-failed">Couldn’t approve — try again.</span>
        )}
        <span className="type-meta text-text-faint">
          or reply below to iterate, or open the terminal.
        </span>
      </div>
    </div>
  )
}

// Isolates useChatStream so per-token SSE deltas only re-render the live bubble and strip.
function LiveStreamTail({
  chatId,
  streamable,
  harness,
  turn,
  waiting,
  onIdle,
  onStateChange,
  children,
}: {
  chatId: string
  streamable: boolean
  harness?: Harness
  turn: { start: number; end: number | null } | null
  waiting: boolean
  onIdle: () => void
  onStateChange: (next: { streaming: boolean; statusActive: boolean }) => void
  children: React.ReactNode
}) {
  const { liveText, streaming, status } = useChatStream(chatId, streamable, onIdle)
  const statusActive = !!status && status.phase !== 'idle' && status.phase !== 'waiting'
  useLayoutEffect(() => {
    onStateChange({ streaming, statusActive })
  }, [onStateChange, streaming, statusActive])
  return (
    <>
      {streaming && liveText && (
        <MessageBubble message={{ role: 'assistant', text: liveText, seq: -2 }} live harness={harness} />
      )}
      {children}
      {turn && !waiting && (
        <DocGutter>
          <ActivityStrip
            streaming={streaming}
            label={status?.label}
            startMs={turn.start}
            endMs={turn.end}
          />
        </DocGutter>
      )}
    </>
  )
}

function ActivityStrip({
  streaming,
  label,
  startMs,
  endMs,
}: {
  streaming: boolean
  label?: string
  startMs: number
  endMs: number | null
}) {
  const running = endMs == null
  // Owned here so the 1s tick doesn't re-render the transcript/composer; 0 avoids impure render clock reads.
  const [now, setNow] = useState(0)
  useEffect(() => {
    if (!running) return
    const tick = () => setNow(Date.now())
    const first = setTimeout(tick)
    const id = setInterval(tick, 1000)
    return () => {
      clearTimeout(first)
      clearInterval(id)
    }
  }, [running, startMs])
  const elapsedMs = Math.max(0, (endMs ?? Math.max(now, startMs)) - startMs)
  if (!running) {
    return (
      <div className="flex items-center gap-2 type-meta text-text-faint">
        <span className="size-1.5 rounded-full bg-text-faint" />
        took {formatElapsed(elapsedMs)}
      </div>
    )
  }
  const text = streaming ? 'Replying…' : label || 'Working'
  return (
    <div className="flex items-center gap-2 type-body text-text-muted">
      <span className="size-2 animate-pulse rounded-full bg-accent-live" />
      <span className="min-w-0 truncate">{text}</span>
      <span className="type-meta text-text-faint">· {formatElapsed(elapsedMs)}</span>
    </div>
  )
}

function DayDivider({ iso }: { iso?: string }) {
  const label = dayLabel(iso)
  if (!label) return null
  return (
    <div className="flex items-center gap-3 py-1 type-label text-text-faint">
      <span className="h-px flex-1 bg-border-hairline" />
      <span>{label}</span>
      <span className="h-px flex-1 bg-border-hairline" />
    </div>
  )
}

function PendingBubble({
  entry,
  chatId,
  imageStartIndex,
  onImageClick,
}: {
  entry: OutboxEntry
  chatId: string
  imageStartIndex: number
  onImageClick: (galleryIndex: number) => void
}) {
  const previews = previewsFor(entry.id)
  const failed = entry.status === 'failed'
  return (
    <div className={cn('flex flex-col items-end gap-1', !failed && 'opacity-70')}>
      <MessageBubble
        message={{ role: 'user', text: entry.text, seq: -1 }}
        chatId={chatId}
        previewImages={previews}
        // Restored entries have no objectURLs and unpersisted bytes aren't fetchable yet.
        stagedFiles={previews.length ? undefined : entry.images}
        imageStartIndex={imageStartIndex}
        onImageClick={onImageClick}
      />
      {failed ? (
        <div className="flex flex-wrap items-center justify-end gap-2 px-1 type-meta text-status-failed">
          <TriangleAlert size={12} className="flex-none" />
          <span>Couldn’t send{entry.error ? ` — ${entry.error}` : ''}</span>
          <button
            onClick={() => retryEntry(entry.id)}
            className="inline-flex items-center gap-1 rounded border border-status-failed/40 px-1.5 py-0.5 font-medium hover:bg-status-failed/10"
          >
            <RefreshCw size={11} />
            Try again
          </button>
          <button
            onClick={() => discardEntry(entry.id)}
            className="rounded px-1.5 py-0.5 text-text-faint hover:bg-surface-hover hover:text-text-body"
          >
            Discard
          </button>
        </div>
      ) : (
        <span className="px-1 type-meta text-text-faint">
          {entry.status === 'sent'
            ? 'Sent'
            : entry.attempts > 0
              ? `Reconnecting — attempt ${entry.attempts + 1} of ${MAX_ATTEMPTS}`
              : 'Sending…'}
        </span>
      )}
    </div>
  )
}

function MessageBubble({
  message,
  live,
  chatId,
  viewerEmail,
  shared,
  harness,
  previewImages,
  stagedFiles,
  imageStartIndex = 0,
  onImageClick,
}: {
  message: Message
  live?: boolean
  chatId?: string
  viewerEmail?: string
  shared?: boolean
  harness?: Harness
  previewImages?: string[]
  stagedFiles?: PromptImage[]
  imageStartIndex?: number
  onImageClick?: (galleryIndex: number) => void
}) {
  const asDocument = useLayoutParts().transcript === 'document'
  if (message.origin === 'action') return <ActionNote message={message} />
  if (message.role === 'system') {
    // Multi-line system text is TUI command output (e.g. /context, /compact) needing monospace alignment.
    if (message.text.includes('\n')) {
      return (
        <div className={asDocument ? 'pl-7 max-sm:pl-0' : 'flex justify-center'}>
          <div className={cn('w-full overflow-hidden rounded-xl border border-border-hairline bg-surface-hover', !asDocument && 'max-w-[85%]')}>
            <div className="flex items-center gap-1.5 border-b border-border-hairline px-3 py-1.5 type-meta text-text-muted">
              <Terminal size={12} />
              <span>command output</span>
            </div>
            <pre data-zoom-code className="overflow-x-auto px-3 py-2 type-code text-text-body">
              {message.text}
            </pre>
          </div>
        </div>
      )
    }
    return (
      <div className="flex justify-center">
        <span className="rounded-full bg-surface-hover px-3 py-1 type-meta text-text-muted">
          {message.text}
        </span>
      </div>
    )
  }
  if (message.origin === 'vcs') {
    return (
      <div className="flex items-center gap-2 pl-1.5 type-meta text-text-faint" title={clockTime(message.createdAt) || undefined}>
        <span className="flex-none" aria-label="VCS event">
          <GitPullRequest size={12} />
        </span>
        <div className="min-w-0 flex-1 truncate [&_*]:type-meta! [&_*]:!text-text-faint [&_blockquote]:hidden [&_p]:inline">
          <Markdown>{message.text}</Markdown>
        </div>
      </div>
    )
  }
  if (message.origin === 'stakeholder' || message.origin === 'review') {
    const review = message.origin === 'review'
    const who = message.sender || message.senderEmail || (review ? 'Reviewer' : 'External')
    const ts = clockTime(message.createdAt)
    return (
      <div className="flex gap-3">
        <Avatar
          name={message.sender}
          email={message.senderEmail}
          sizePx={24}
          className="mt-0.5"
          title={review ? `Review comment from ${who}` : `External reply from ${who}`}
        />
        <div className="min-w-0 flex-1">
          <div className="mb-0.5 flex items-center gap-1.5 type-meta font-medium text-text-muted">
            <span>{who}</span>
            <span className="text-text-faint">{review ? 'commented' : 'answered'}</span>
          </div>
          <div className="inline-block max-w-[85%] whitespace-pre-wrap break-words rounded-2xl rounded-tl-sm border border-border-hairline bg-surface-card px-4 py-2.5 type-body text-text-body">
            {message.text}
          </div>
          {ts && <span className="mt-1 block type-meta text-text-faint">{ts}</span>}
        </div>
      </div>
    )
  }
  if (message.origin === 'parent' || message.origin === 'child') {
    const fromParent = message.origin === 'parent'
    const Icon = fromParent ? ChevronsDown : ChevronsUp
    const who = fromParent ? 'Flagship' : message.sender || 'Fleet vessel'
    const ts = clockTime(message.createdAt)
    return (
      <div className="flex gap-3">
        <span
          className="mt-0.5 flex size-6 flex-none items-center justify-center rounded-full bg-surface-hover text-text-muted"
          title={fromParent ? 'Message from the flagship' : `Message from fleet vessel ${who}`}
        >
          <Icon size={14} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="mb-0.5 flex items-center gap-1.5 type-meta font-medium text-text-muted">
            <span>{who}</span>
            <span className="text-text-faint">{fromParent ? 'delegated this' : 'reported up'}</span>
          </div>
          <div className="inline-block max-w-[85%] whitespace-pre-wrap break-words rounded-2xl rounded-tl-sm border border-border-hairline bg-surface-card px-4 py-2.5 type-body text-text-body">
            {message.text}
          </div>
          {ts && <span className="mt-1 block type-meta text-text-faint">{ts}</span>}
        </div>
      </div>
    )
  }
  if (message.origin === 'peer') {
    const ts = clockTime(message.createdAt)
    const from = message.sender || 'Another chat'
    return (
      <div className="flex gap-3">
        <span
          className="mt-0.5 flex size-6 flex-none items-center justify-center rounded-full bg-surface-hover text-text-muted"
          title={`Message from your chat ${from}`}
        >
          <ArrowLeftRight size={14} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="mb-0.5 flex items-center gap-1.5 type-meta font-medium text-text-muted">
            {message.sender ? (
              <Link to={`/chat/${encodeURIComponent(message.sender)}`} className="hover:text-text-strong hover:underline">
                {from}
              </Link>
            ) : (
              <span>{from}</span>
            )}
            <span className="text-text-faint">sent this</span>
          </div>
          <div className="inline-block max-w-[85%] whitespace-pre-wrap break-words rounded-2xl rounded-tl-sm border border-border-hairline bg-surface-card px-4 py-2.5 type-body text-text-body">
            {message.text}
          </div>
          {ts && <span className="mt-1 block type-meta text-text-faint">{ts}</span>}
        </div>
      </div>
    )
  }
  if (message.origin === 'mcp') {
    const ts = clockTime(message.createdAt)
    const who = message.authorName || message.authorEmail
    return (
      <div data-part="prompt" className="flex flex-col items-end gap-1">
        <span className="flex items-center gap-1.5 px-1 type-meta font-medium text-text-muted" title="Sent through an MCP client its person connected">
          <Plug size={13} />
          <span>
            {who && `${who} via `}
            {message.sender || 'MCP client'} · over MCP
          </span>
        </span>
        <div className="max-w-[85%] rounded-2xl rounded-br-sm bg-surface-card px-4 py-2.5 type-body text-text-strong shadow-sm">
          <div className="whitespace-pre-wrap break-words">{message.text}</div>
        </div>
        {ts && <span className="px-1 type-meta text-text-faint">{ts}</span>}
      </div>
    )
  }
  if (message.origin === 'terminal') {
    const ts = clockTime(message.createdAt)
    return (
      <div className="flex flex-col items-end gap-1">
        <span
          className="flex items-center gap-1.5 px-1 type-meta font-medium text-text-muted"
          title="Typed directly into the session terminal"
        >
          <Terminal size={13} />
          <span>typed in terminal</span>
        </span>
        <div className="max-w-[85%] rounded-2xl rounded-br-sm bg-surface-card px-4 py-2.5 type-body text-text-strong shadow-sm">
          <div className="whitespace-pre-wrap break-words">{message.text}</div>
        </div>
        {ts && <span className="px-1 type-meta text-text-faint">{ts}</span>}
      </div>
    )
  }
  if (message.role === 'user') {
    const srcs = messageImageSrcs(message, chatId, previewImages)
    const files = messageFiles(message, chatId)
    const ts = clockTime(message.createdAt)
    const showAuthor =
      !!message.authorEmail &&
      !!viewerEmail &&
      (shared || message.authorEmail.toLowerCase() !== viewerEmail.toLowerCase())
    return (
      <div data-part="prompt" className="flex flex-col items-end gap-1">
        {showAuthor && (
          <span className="flex items-center gap-1.5 px-1 type-meta font-medium text-text-muted">
            <Avatar
              name={message.authorName}
              email={message.authorEmail}
              sizePx={16}
              title={message.authorEmail}
            />
            <span>{message.authorName || message.authorEmail}</span>
          </span>
        )}
        <div className="max-w-[85%] rounded-2xl rounded-br-sm bg-surface-card px-4 py-2.5 type-body text-text-strong shadow-sm">
          <TurnAttachments
            srcs={srcs}
            files={files}
            stagedFiles={stagedFiles}
            imageStartIndex={imageStartIndex}
            onImageClick={onImageClick}
          />
          {message.text && <div className="whitespace-pre-wrap break-words">{message.text}</div>}
        </div>
        {ts && <span className="px-1 type-meta text-text-faint">{ts}</span>}
      </div>
    )
  }
  const agent = agentInfo({ harness })
  if (asDocument) {
    const ts = clockTime(message.createdAt)
    return (
      <div data-part="reply">
        <div className="mb-1 flex items-center gap-2 type-ui">
          <span aria-hidden className="flex size-5 flex-none items-center justify-center rounded-md bg-accent-live text-surface-app">
            <TridentMark size={12} />
          </span>
          <span className="font-semibold text-text-strong" title={agent.short}>Poseidon</span>
          {!live && ts && <span className="type-meta text-text-faint">· {ts}</span>}
        </div>
        <div className="min-w-0 pl-7 max-sm:pl-0">
          <Markdown visualizations>{message.text}</Markdown>
          {live && <span className="ml-0.5 inline-block h-3.5 w-1.5 animate-pulse bg-text-faint align-middle" />}
        </div>
      </div>
    )
  }
  return (
    <div className="flex gap-3">
      <span
        className="mt-0.5 flex size-6 flex-none items-center justify-center rounded-full text-[11px]"
        style={{ background: 'color-mix(in srgb, ' + agent.tintVar + ' 18%, transparent)' }}
        title={agent.short}
      >
        ✨
      </span>
      <div className="min-w-0 flex-1">
        <Markdown visualizations>{message.text}</Markdown>
        {live && <span className="ml-0.5 inline-block h-3.5 w-1.5 animate-pulse bg-text-faint align-middle" />}
        {!live && clockTime(message.createdAt) && (
          <span className="mt-1 block type-meta text-text-faint">
            {clockTime(message.createdAt)}
          </span>
        )}
      </div>
    </div>
  )
}

// TurnAttachments are a human turn's images and files, inside its bubble.
function TurnAttachments({
  srcs,
  files,
  stagedFiles,
  imageStartIndex,
  onImageClick,
}: {
  srcs: ReturnType<typeof messageImageSrcs>
  files: ReturnType<typeof messageFiles>
  stagedFiles?: PromptImage[]
  imageStartIndex: number
  onImageClick?: (galleryIndex: number) => void
}) {
  const row = 'mb-1.5 flex flex-wrap justify-end gap-1.5'
  return (
    <>
      {srcs.length > 0 && (
        <div className={row}>
          {srcs.map((s, i) => (
            <button
              key={i}
              type="button"
              onClick={() => onImageClick?.(imageStartIndex + i)}
              className="cursor-zoom-in overflow-hidden rounded-lg border border-border-hairline transition-opacity hover:opacity-90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
            >
              <img
                src={s.src}
                alt={s.alt}
                className="max-h-48 max-w-[220px] object-contain"
              />
            </button>
          ))}
        </div>
      )}
      {stagedFiles && stagedFiles.length > 0 && (
        <div className={row}>
          {stagedFiles.map((f, i) => (
            <span
              key={i}
              className="flex max-w-[220px] items-center gap-1.5 rounded-lg border border-border-hairline px-2 py-1 type-ui text-text-muted"
            >
              <FileText size={14} className="flex-none" />
              <span className="truncate">{f.filename || 'attachment'}</span>
            </span>
          ))}
        </div>
      )}
      {files.length > 0 && (
        <div className={row}>
          {files.map((f, i) => (
            <a
              key={i}
              href={f.href}
              target="_blank"
              rel="noreferrer"
              className="flex max-w-[220px] items-center gap-1.5 rounded-lg border border-border-hairline px-2 py-1 type-ui text-text-muted transition-colors hover:bg-surface-hover"
            >
              <FileText size={14} className="flex-none" />
              <span className="truncate">{f.name}</span>
            </a>
          ))}
        </div>
      )}
    </>
  )
}

// A chat started outside the dashboard is answered where it started; the
// dashboard only mirrors it.
function readOnlyPlaceholder(source: string): string {
  const owned = chatSource(source)?.readOnlyPlaceholder
  if (owned) return owned
  switch (source) {
    case 'vcs':
      return 'Started on a pull request or issue — mention Poseidon there to reply'
    default:
      return 'This chat has no active vessel'
  }
}

function Composer({
  contextFill,
  contextBaseline,
  onSend,
  disabled,
  gone,
  goneAction,
  chat,
  session,
  agent,
  chatId,
  running,
  onInterrupt,
  interrupting,
  prefill,
  keys,
  onLeave,
  placeholder,
}: {
  contextFill: number
  contextBaseline?: number
  onSend: (text: string, images: PromptImage[], previews: string[]) => void
  // A retried message handed back for editing; n changes per retry so the same text can land twice.
  prefill?: { text: string; n: number }
  disabled?: boolean
  gone?: ChatHostGone
  // What a module offers the gone chat instead of a new one (useGoneChatAction).
  goneAction?: string
  chat: Chat
  session?: Session
  // What the chat runs on: its session, or once gone, what was recorded of it.
  agent?: ChatAgent
  chatId: string
  running?: boolean
  onInterrupt?: () => void
  interrupting?: boolean
  // Whether composer.focus and composer.leave reach this composer.
  keys?: boolean
  // After Esc took focus out of the box: puts the message cursor on the latest message.
  onLeave?: () => void
  placeholder?: string
}) {
  const column = useChatColumn()
  const [text, setDraft] = useDraft(`draft.${chatId}`)
  const ref = useRef<HTMLTextAreaElement>(null)
  const ci = useComposerImages()
  const setModel = useSetModel()
  const setEffort = useSetEffort()
  const serverModel = chatModel(chat, agent) ?? ''
  const modelTarget = session?.name || chat.vessel
  // Harness is locked once the pod exists (canSwitch stays false) to avoid cross-backend ids.
  const harness = sessionHarness(agent)
  const modelUnknown = !!gone && (!agent || !effectiveModel(serverModel, harness).id)
  const [pickedModel, setPickedModel] = useState<string | null>(null)
  const currentModel = pickedModel ?? serverModel
  const serverEffort = chatEffort(chat, agent)
  const [pickedEffort, setPickedEffort] = useState<Effort | null>(null)
  const currentEffort = pickedEffort ?? serverEffort
  if (pickedModel !== null && pickedModel === serverModel) setPickedModel(null)
  const ctxWindow = contextWindow(effectiveModel(currentModel, harness).id)
  const compact = useCompactAction(modelTarget, chat)
  const canCompact = !!modelTarget && session?.phase === 'Running' && !disabled
  if (pickedEffort !== null && pickedEffort === serverEffort) setPickedEffort(null)

  const [appliedPrefill, setAppliedPrefill] = useState(0)
  if (prefill && prefill.n !== appliedPrefill) {
    setAppliedPrefill(prefill.n)
    setDraft(prefill.text)
  }
  useEffect(() => {
    const el = ref.current
    if (!prefill || !el) return
    el.focus()
    el.setSelectionRange(el.value.length, el.value.length)
  }, [prefill])

  const skills = session?.packs?.skills
  const slashCommands = harnessCaps(harness).slashCommands
  const slash = useSlashAutocomplete(ref, text, setDraft, slashCommands, skills)
  const rows = useMediaQuery(SMALL_WINDOW) ? 1 : 2

  const canSend = !disabled && !ci.uploading && (!!text.trim() || ci.hasReady)

  const submit = () => {
    if (!canSend) return
    const { images, previews } = ci.flush()
    onSend(text.trim(), images, previews)
    setDraft('')
  }

  return (
    <div className="flex-none px-4 pb-[max(1.25rem,env(safe-area-inset-bottom))] pt-2 md:px-5 md:pb-5 small:pb-[max(0.75rem,env(safe-area-inset-bottom))]">
      <div className={cn('mx-auto', column)}>
        {!disabled &&
          composerSlot().map(({ id, Component }) => (
            <SlotBoundary key={id} moduleId={id} slot="ComposerAccessory" resetKey={chat.id}>
              <Component
                chat={chat}
                session={session}
                sessionKey={chat.sessionKey ?? ''}
                running={!!running}
                onPick={(t) => onSend(t, [], [])}
              />
            </SlotBoundary>
          ))}
        <ComposerBox onFiles={ci.addFiles} disabled={disabled} className="p-3 shadow-lg small:p-2">
          <ComposerImages images={ci.images} onRemove={ci.remove} />
          <div className="flex flex-col gap-1">
            <ComposerTextarea
              textareaRef={ref}
              value={text}
              onChange={setDraft}
              onFiles={ci.addFiles}
              onSubmit={submit}
              disabled={disabled}
              rows={rows}
              keys={keys}
              onLeave={onLeave}
              onKeyDownExtra={slash.onKeyDown}
              overlays={slash.overlay}
              placeholder={
                placeholder ??
                (gone
                  ? gonePlaceholder(gone, goneAction)
                  : chat.viewOnly
                    ? 'You can view this chat — fork it to continue in your own session'
                    : disabled
                      ? readOnlyPlaceholder(chat.source)
                      : slashCommands
                        ? 'Ask for follow-up changes, attach images, or / for commands'
                        : 'Ask for follow-up changes or attach images')
              }
              className="min-h-[3.25rem] px-1 pb-1 small:min-h-0"
            />
            <div className="flex items-center gap-1">
              {!modelUnknown && <ModelPicker
                harness={harness}
                model={currentModel}
                disabled={!modelTarget || !!gone || !!chat.viewOnly || setModel.isPending || setEffort.isPending}
                onSelect={(_p, next) => {
                  if (next === currentModel || !modelTarget) return
                  setPickedModel(next)
                  setModel.mutate({ vessel: modelTarget, model: next, ...chatTarget(chat) })
                }}
                effort={currentEffort}
                onEffort={(next) => {
                  if (next === currentEffort || !modelTarget) return
                  setPickedEffort(next)
                  setEffort.mutate({
                    vessel: modelTarget,
                    effort: next,
                    ...chatTarget(chat),
                  })
                }}
                note={
                  setModel.isPending || setEffort.isPending
                    ? 'saving…'
                    : pickedModel !== null || pickedEffort !== null
                      ? 'saved — applies from your next message'
                      : 'applies from your next message'
                }
              />}
              <AttachButton onFiles={ci.addFiles} disabled={disabled} />
              {draftToolSlot().map(({ id, Component }) => (
                <SlotBoundary key={id} moduleId={id} slot="DraftTool" resetKey={chat.id}>
                  <Component draft={text} setDraft={setDraft} disabled={disabled} />
                </SlotBoundary>
              ))}
              {chatSlot('ComposerTool').map(({ id, Component }) => (
                <SlotBoundary key={id} moduleId={id} slot="ComposerTool" resetKey={chat.id}>
                  <Component chat={chat} session={session} sessionKey={chat.sessionKey ?? ''} gone={gone} />
                </SlotBoundary>
              ))}
              <div className="flex-1" />
              {!!ctxWindow && contextFill > 0 && (
                <ContextMeter
                  tokens={contextFill}
                  window={ctxWindow}
                  baseline={contextBaseline}
                  onCompact={canCompact ? compact.run : undefined}
                  compactState={compact.pending ? 'pending' : compact.queued ? 'queued' : undefined}
                />
              )}
              {running && onInterrupt && !chat.viewOnly ? (
                <button
                  onClick={onInterrupt}
                  disabled={interrupting}
                  aria-label="Stop the current turn"
                  title="Stop — sent the wrong prompt?"
                  className="flex size-9 flex-none items-center justify-center rounded-full bg-status-failed text-white disabled:opacity-40"
                >
                  <Square size={16} className="fill-current" />
                </button>
              ) : (
                <button
                  onClick={submit}
                  disabled={!canSend}
                  aria-label="Send"
                  className="flex size-9 flex-none items-center justify-center rounded-full bg-primary text-primary-foreground disabled:opacity-40"
                >
                  <ArrowUp size={18} />
                </button>
              )}
            </div>
          </div>
          {(setModel.isError || setEffort.isError) && (
            <p className="px-1 pt-1 type-meta text-status-failed">
              Couldn’t change the {setModel.isError ? 'model' : 'effort'} — try again.
            </p>
          )}
        </ComposerBox>
        {keys && <ModeLine send="send" />}
      </div>
    </div>
  )
}


// Back-to-back VCS events fold into their newest one; runs of one stay as they are.
function vcsEventRuns(messages: Message[]): ({ start: number; end: number } | undefined)[] {
  const runs: ({ start: number; end: number } | undefined)[] = new Array(messages.length)
  for (let i = 0; i < messages.length; ) {
    let j = i
    while (j < messages.length && messages[j].origin === 'vcs') j++
    if (j - i >= 2) {
      const run = { start: i, end: j - 1 }
      for (let k = i; k < j; k++) runs[k] = run
    }
    i = j > i ? j : i + 1
  }
  return runs
}
