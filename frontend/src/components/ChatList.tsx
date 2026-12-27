import { useEffect, useEffectEvent, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { Search, ChevronRight, Loader2, Gauge, GitMerge, Hourglass, LocateFixed, Mail, MailOpen, Moon, MoreHorizontal, Check, RotateCcw, TriangleAlert, X } from 'lucide-react'
import { holdUnread, releaseUnread, useHeldUnread } from '@/lib/unreadHold'
import { CHAT_DELETE, dropSidebarRows, sidebarRows, useChatSearch, useForkChat, useRemoveChatsLater, useRenameChat, useCompleteLater, useSetChatRead, useShareChat, useUser } from '@/api/hooks'
import type { Chat, ChatSearchResult, Session, SidebarResponse, SidebarServerSection, UserSummary } from '@/api/types'
import { agentInfo, isOwnChat, PHASE_LABEL, usageLimited } from '@/lib/sessions'
import { Avatar } from '@/components/Avatar'
import { chatRouteId, spawning } from '@/lib/chat'
import { CHAT_SPLIT_MIN_WIDTH, endChatDrag, openToSide, startChatDrag } from '@/lib/splitChat'
import { useDebounced } from '@/lib/useDebounced'
import { useMediaQuery } from '@/lib/useMediaQuery'
import { timeAgo, timeUntil } from '@/lib/format'
import { useUnsentChatIds } from '@/lib/outbox'
import { useListClock } from '@/lib/listClock'
import { isShareDialogOpen, openShareDialog } from '@/lib/shareDialog'
import { chatCountdown, chatSource, chatTouched, sidebarRenderer, useBulkChatActions, useChatPatch, useChatRowActions } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import type { SidebarRendererProps, SidebarRowDrop } from '@/modules/types'
import { setSidebarFold, sidebarFoldOpen, useSidebarFold, useSidebarFolds } from '@/lib/sidebarFold'
import { applySidebarMoves, setSidebarSearching, showMoreRows, useSidebarMoves, useSidebarView } from '@/lib/sidebarView'
import { holdSidebar } from '@/lib/sidebarHold'
import { slideRowActions } from '@/lib/sidebarPrefs'
import { flash, keyHint, LIST_SCOPE, useKeyCommand } from '@/lib/keymap'
import { useLayoutParts } from '@/lib/layoutParts'
import { glideBy } from '@/lib/smoothScroll'
import { ls } from '@/lib/storage'
import { cn } from '@/lib/utils'
import { usePendingIds } from '@/lib/pendingAction'
import { useSwipe, type SwipeEnd } from '@/lib/useSwipe'
import { ContextMenu, ContextMenuContent, ContextMenuTrigger } from '@/components/ui/context-menu'
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { ChatActionPalette } from '@/components/chat/ChatActionPalette'
import { SelectionBar } from '@/components/chat/ChatListBars'
import { ChatRowMenu } from '@/components/chat/ChatRowMenu'
import { focusRename, isFrequentRowAction, type RowAction } from '@/components/chat/chatRowActions'
import { stateReasonLabel, word } from '@/lib/wording'

const NO_CHATS: Chat[] = []

export function ChatList({
  onNavigate,
  query: controlledQuery,
  tab = '',
  compact: compactProp,
  keyboard = false,
}: {
  onNavigate?: () => void
  // Set by a layout with a search of its own: the list filters by it and draws no box.
  query?: string
  // The rules tab to show, by id; "" is the rules' first.
  tab?: string
  // Denser rows that name every chat's owner.
  compact?: boolean
  // j / k step through the rows and r opens the first chat that needs you, while no field has focus.
  keyboard?: boolean
}) {
  const navigate = useNavigate()
  const { chatId } = useParams()
  const fromLayout = useLayoutParts().chatList
  const compact = compactProp ?? fromLayout?.compact ?? false
  const { data: served } = useSidebarView(tab)
  const patch = useChatPatch()
  const deleting = usePendingIds(CHAT_DELETE)
  const moved = useSidebarMoves()
  // The server's sections with the reader's unconfirmed changes drawn in and deleted chats left out.
  const fresh = useMemo(() => {
    if (!served) return undefined
    return dropSidebarRows(applySidebarMoves(sidebarRows(served, patch), moved), deleting)
  }, [served, patch, deleting, moved])
  const { holding, listProps } = useListHold()
  const [dragId, setDragId] = useState<string | null>(null)
  const [dragged, setDragged] = useState<string>()
  // While the reader points at the list or drags a row, every row stays where it is drawn (lib/sidebarHold).
  const hold = (holding || dragId !== null) && !!fresh
  const [held, setHeld] = useState<HeldView>({ fresh, view: fresh, acted: NONE })
  if (held.fresh !== fresh || (!hold && held.view !== fresh)) {
    const acted = hold ? new Set([...held.acted, ...moved.keys(), ...deleting]) : NONE
    setHeld({ fresh, view: hold && held.view ? holdSidebar(held.view, fresh, acted, dragged) : fresh, acted })
  }
  const view = held.view
  // Every chat the list holds, once: what actions, selection and the palette look chats up in.
  const allChats = useMemo(() => {
    if (!view) return NO_CHATS
    const byId = new Map<string, Chat>()
    for (const s of view.sections) for (const g of s.groups) for (const c of g.chats) if (!byId.has(c.id)) byId.set(c.id, c)
    for (const c of view.nested) if (!byId.has(c.id)) byId.set(c.id, c)
    return [...byId.values()]
  }, [view])
  const rootIds = useMemo(() => new Set((view?.sections ?? []).flatMap((s) => s.groups.flatMap((g) => g.chats.map((c) => c.id)))), [view])
  const { data: viewer } = useUser()
  const listRef = useRef<HTMLDivElement>(null)
  const listContentRef = useRef<HTMLDivElement>(null)
  const removeLater = useRemoveChatsLater()
  const renameChat = useRenameChat()
  const forkChat = useForkChat()
  const completeLater = useCompleteLater()
  const now = useListClock(allChats)
  const moduleRowActions = useChatRowActions()
  const bulkExtra = useBulkChatActions()
  const setChatRead = useSetChatRead()
  const heldUnread = useHeldUnread()
  const unsentIds = useUnsentChatIds()
  const [ownQuery, setQuery] = useState('')
  // What / types into the list while the layout owns the query but draws no box for it.
  const [keyQuery, setKeyQuery] = useState('')
  const [filtering, setFiltering] = useState(false)
  const searchRef = useRef<HTMLInputElement>(null)
  const query = (controlledQuery ?? ownQuery) || keyQuery
  // Deliberately not persisted so team-wide search never becomes a silent default.
  const [teamScope, setTeamScope] = useState(false)
  const settledQuery = useDebounced(query)
  // Filtering reads every section's rows, closed ones included.
  const filteringList = !!settledQuery.trim()
  useEffect(() => {
    setSidebarSearching(filteringList)
    return () => setSidebarSearching(false)
  }, [filteringList])
  const { data: searchHits = [], isFetching } = useChatSearch(settledQuery, teamScope)
  const searching = query.trim().length >= 2 && (isFetching || settledQuery !== query)
  const SearchIcon = searching ? Loader2 : Search

  const onToggleRead = (c: Chat, currentlyUnread: boolean) => {
    if (setChatRead.isPending) return
    if (currentlyUnread) releaseUnread(c.id)
    else if (chatRouteId(c) === chatId) holdUnread(c.id)
    setChatRead.mutate({ chatId: c.id, read: currentlyUnread })
  }

  // Rename edits the title in its row. A manual title wins over the auto-summary and doesn't
  // reorder the sidebar (the server leaves last_message_at untouched).
  const [renamingId, setRenamingId] = useState<string>()
  const onRenameChat = (c: Chat) => setRenamingId(c.id)
  const onRenamed = (c: Chat, next?: string) => {
    setRenamingId(undefined)
    const title = next?.trim()
    if (title && title !== chatTitle(c)) renameChat.mutate({ chatId: c.id, title })
    requestAnimationFrame(() => rowEls().find((a) => a.dataset.chatId === c.id)?.focus())
  }

  // Fork: continue the chat as a sibling session on the same vessel, nested
  // under it. No confirm — the original is untouched and the fork is one delete away.
  const onForkChat = (c: Chat) => {
    if (forkChat.isPending) return
    forkChat.mutate(
      { chatId: c.id },
      {
        onSuccess: (res) => {
          navigate(`/chat/${encodeURIComponent(res.sessionKey || res.id)}`)
          onNavigate?.()
        },
      },
    )
  }

  const onDeleteChats = (cs: Chat[]) => {
    if (cs.length === 0) return
    const removals = cs.map((c) => ({ id: c.id, shared: !!c.ownerEmail, hides: collectSubtree(c, lineage) }))
    const hidden = removals.flatMap((r) => r.hides)
    const subs = hidden.length - cs.length
    const label =
      (cs.length === 1 ? `“${chatTitle(cs[0])}”` : `${cs.length} chats`) +
      (subs > 0 ? ` and ${subs} fleet vessel${subs === 1 ? '' : 's'}` : '')
    const open = allChats.find((x) => chatRouteId(x) === chatId)
    removeLater(removals, `${cs.every((c) => c.ownerEmail) ? 'Removed' : 'Deleted'} ${label}`)
    if (open && hidden.includes(open.id)) navigate('/')
  }
  const onDeleteChat = (c: Chat) => onDeleteChats([c])

  const sessionFor = (c: Chat) => c.live

  const onCompleteChat = (c: Chat) => {
    if (!c.completed && chatRouteId(c) === chatId) {
      const byRoute = new Map(allChats.map((x) => [chatRouteId(x), x]))
      // Read off the DOM rather than listRef: actionsFor runs during render and the compiler forbids refs there.
      const list = document.querySelector(`a[data-chat-row="${CSS.escape(chatId)}"]`)?.closest(`[data-keyscope="${LIST_SCOPE}"]`)
      const rows = Array.from(list?.querySelectorAll<HTMLAnchorElement>('a[data-chat-row]') ?? []).map((a) => byRoute.get(a.dataset.chatRow ?? ''))
      const at = rows.findIndex((x) => x?.id === c.id)
      const open = (x?: Chat) => !!x && x.id !== c.id && !x.completed && x.state !== 'done'
      const next = rows.slice(at + 1).find(open) ?? rows.slice(0, Math.max(at, 0)).findLast(open)
      navigate(next ? `/chat/${chatRouteId(next)}` : '/')
    }
    completeLater([c.id], !c.completed, c.completed ? `Reopened “${chatTitle(c)}”` : `Marked “${chatTitle(c)}” done`)
  }

  const shownSections = useMemo(() => filterSections(view?.sections ?? [], view?.nested ?? NO_CHATS, query), [view, query])
  const childrenByParent = useMemo(() => nestedChildren(view?.nested ?? NO_CHATS, query), [view, query])
  const lineage = childrenByParent

  const [allAsks, setAllAsks] = useState(false)

  const inTranscripts = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return []
    const listed = new Map(allChats.map((c) => [c.id, c]))
    return searchHits.filter((h) => {
      const local = listed.get(h.id)
      return !local || !chatMatches(local, q)
    })
  }, [allChats, query, searchHits])

  // A device that hovers gets read, done and pin as buttons on the row, so its menu leaves them out.
  const canHover = useMediaQuery('(hover: hover)')
  const slideActions = slideRowActions.use()
  const allowSplit = useMediaQuery(`(min-width: ${CHAT_SPLIT_MIN_WIDTH}px)`)

  // Every action a row offers, in menu order: the menu, the hover buttons, a swipe and the
  // . palette all read this one list.
  const actionsFor = (c: Chat, top: boolean): RowAction[] => {
    const active = chatRouteId(c) === chatId
    const unread = !!c.unread && (!active || heldUnread.has(c.id))
    const out: RowAction[] = [{ id: 'read', label: unread ? 'Mark as read' : 'Mark as unread', run: () => onToggleRead(c, unread) }]
    if (allowSplit && !active)
      out.push({
        id: 'side',
        label: 'Open to the side',
        run: () => openToSide(chatRouteId(c), chatTitle(c)),
      })
    if (!c.ownerEmail && (c.completed || c.state !== 'done'))
      out.push({ id: 'done', label: c.completed ? 'Reopen chat' : 'Mark as done', run: () => onCompleteChat(c) })
    out.push(...moduleRowActions(c, { top, now }))
    if (!c.ownerEmail) out.push({ id: 'share', label: 'Share…', run: () => openShareDialog(c.id) })
    out.push({ id: 'rename', label: 'Rename…', run: () => onRenameChat(c) })
    // The fork runs as a second session in this chat's pod: a read-only chat has no pod, and a viewer may not prompt it.
    if (c.vessel && !c.viewOnly) out.push({ id: 'fork', label: 'Fork chat', run: () => onForkChat(c) })
    // Only a chat that owns its vessel 1:1 can change hands; you keep it as a shared chat you can edit.
    if (!c.ownerEmail && c.vessel && isOwnChat(c, c.live)) out.push({ id: 'transfer', label: 'Transfer ownership', run: () => {} })
    out.push({
      id: 'delete',
      label: c.ownerEmail ? 'Remove from my list' : 'Delete chat',
      danger: !c.ownerEmail,
      run: () => onDeleteChat(c),
    })
    return out
  }
  const isTop = (c: Chat) => rootIds.has(c.id)

  const activeChat = chatId ? allChats.find((c) => chatRouteId(c) === chatId) : undefined

  // Selected chats, in the order picked; anchor is where a shift-click range starts.
  const [selected, setSelected] = useState<string[]>([])
  const [anchor, setAnchor] = useState<string>()
  const selectedSet = useMemo(() => new Set(selected), [selected])
  const toggleSelect = (id: string, range: boolean) => {
    // A chat shown twice (a copy) takes one place in the order: its first.
    const order = [...new Set(rowEls().map((a) => a.dataset.chatId ?? ''))]
    // Like a file list, a first shift-click ranges from the open chat.
    const from = order.indexOf(anchor ?? activeChat?.id ?? '')
    const to = order.indexOf(id)
    if (range && from >= 0 && to >= 0) {
      const span = order.slice(Math.min(from, to), Math.max(from, to) + 1)
      setSelected((s) => [...s, ...span.filter((x) => !s.includes(x))])
    } else setSelected((s) => (s.includes(id) ? s.filter((x) => x !== id) : [...s, id]))
    setAnchor(id)
  }
  const clearSelection = () => {
    setSelected([])
    setAnchor(undefined)
  }
  const selectedChats = () => selected.map((id) => allChats.find((c) => c.id === id)).filter((c): c is Chat => !!c)
  const shareChat = useShareChat()
  const bulk = {
    done: () => {
      const cs = selectedChats().filter((c) => !c.ownerEmail && c.state !== 'done')
      if (cs.length === 0) return
      completeLater(cs.map((c) => c.id), true, cs.length === 1 ? `Marked “${chatTitle(cs[0])}” done` : `Marked ${cs.length} chats done`)
    },
    read: () => {
      for (const c of selectedChats()) if (c.unread) setChatRead.mutate({ chatId: c.id, read: true })
    },
    share: (u: UserSummary) => {
      for (const c of selectedChats()) if (!c.ownerEmail) shareChat.mutate({ chatId: c.id, userId: u.id })
      flash(`Shared with ${u.name || u.email} · can view`)
    },
    delete: () => {
      const cs = selectedChats()
      const taken = new Set(cs.flatMap((c) => collectSubtree(c, lineage).slice(1)))
      onDeleteChats(cs.filter((c) => !taken.has(c.id)))
    },
  }
  const bulkThen = (fn: () => void) => () => {
    fn()
    clearSelection()
  }

  // A phone has no hover buttons, so it says once that rows swipe.
  const coarse = useMediaQuery('(pointer: coarse)')
  const [swipeHint, setSwipeHint] = useState(() => !ls.get('swipeHintSeen'))
  const hideSwipeHint = () => {
    ls.set('swipeHintSeen', '1')
    setSwipeHint(false)
  }

  // The chat the . palette acts on.
  const [paletteFor, setPaletteFor] = useState<string>()
  const paletteChat = paletteFor ? allChats.find((c) => c.id === paletteFor) : undefined

  // List keys (lib/keymap): j / k move focus along the rendered rows, so Enter opens one; h jumps in;
  // x and p act on the focused row; r opens the first chat waiting on you.
  const firstLifted = shownSections.find((s) => s.id === 'needs-you')?.groups[0]?.chats[0]
  const rowEls = () => Array.from(listRef.current?.querySelectorAll<HTMLAnchorElement>('a[data-chat-row]') ?? [])
  const focusRow = (row?: HTMLAnchorElement) => {
    if (!row) return false
    row.focus()
    row.scrollIntoView?.({ block: 'nearest' })
  }
  const step = (by: 1 | -1) => {
    const rows = rowEls()
    const at = rows.indexOf(document.activeElement as HTMLAnchorElement)
    const from = at >= 0 ? at : rows.findIndex((a) => a.dataset.chatRow === chatId)
    return focusRow(rows[from < 0 ? 0 : Math.min(rows.length - 1, Math.max(0, from + by))])
  }
  const focusedChat = () => {
    const id = document.activeElement?.closest<HTMLElement>('[data-chat-row]')?.dataset.chatRow
    return id ? allChats.find((c) => chatRouteId(c) === id) : undefined
  }
  // d / u and f / b scroll half or a whole page and keep focus on the row nearest the middle, like vim's cursor.
  const scrollPages = (pages: number) => {
    const el = listRef.current
    if (!el) return false
    const shift = glideBy(el, pages * el.clientHeight) - el.scrollTop
    const mid = el.getBoundingClientRect().top + el.clientHeight / 2
    const near = rowEls().reduce<HTMLAnchorElement | undefined>((best, row) => {
      const d = (r: HTMLAnchorElement) => Math.abs(r.getBoundingClientRect().top - shift - mid)
      return !best || d(row) < d(best) ? row : best
    }, undefined)
    near?.focus({ preventScroll: true })
  }
  const unfilter = () => {
    setKeyQuery('')
    setFiltering(false)
  }
  useKeyCommand('chats.next', () => step(1), keyboard)
  useKeyCommand('chats.prev', () => step(-1), keyboard)
  useKeyCommand('chats.first', () => focusRow(rowEls()[0]), keyboard)
  useKeyCommand('chats.last', () => focusRow(rowEls().at(-1)), keyboard)
  useKeyCommand('chats.halfDown', () => scrollPages(0.5), keyboard)
  useKeyCommand('chats.halfUp', () => scrollPages(-0.5), keyboard)
  useKeyCommand('chats.pageDown', () => scrollPages(1), keyboard)
  useKeyCommand('chats.pageUp', () => scrollPages(-1), keyboard)
  useKeyCommand(
    'chats.filter',
    () => {
      if (controlledQuery === undefined) searchRef.current?.focus()
      else setFiltering(true)
    },
    keyboard,
  )
  useKeyCommand(
    'chats.unfilter',
    () => {
      if (selected.length) return clearSelection()
      if (!keyQuery && !filtering) return false
      unfilter()
    },
    keyboard,
  )
  useKeyCommand('chats.focus', () => focusRow(rowEls().find((a) => a.dataset.chatRow === chatId) ?? rowEls()[0]), keyboard)
  useKeyCommand(
    'chats.waiting',
    () => {
      if (!firstLifted) return false
      navigate(`/chat/${chatRouteId(firstLifted)}`)
      onNavigate?.()
    },
    keyboard,
  )
  useKeyCommand(
    'chat.done',
    () => {
      const c = focusedChat() ?? allChats.find((x) => chatRouteId(x) === chatId)
      if (!c) return false
      onCompleteChat(c)
    },
    keyboard,
  )
  useKeyCommand(
    'chat.rowAction',
    (arg) => {
      const c = focusedChat()
      if (!c) return false
      const action = actionsFor(c, isTop(c)).find((a) => a.id === arg)
      if (!action) return false
      flash(action.label)
      action.run()
    },
    keyboard,
  )
  useKeyCommand(
    'chat.actions',
    () => {
      const c = focusedChat() ?? allChats.find((x) => chatRouteId(x) === chatId)
      if (!c) return false
      setPaletteFor(c.id)
    },
    keyboard,
  )
  useKeyCommand(
    'chat.rename',
    () => {
      const c = focusedChat()
      if (!c) return false
      onRenameChat(c)
    },
    keyboard,
  )
  useKeyCommand(
    'chats.select',
    () => {
      const c = focusedChat()
      if (!c) return false
      toggleSelect(c.id, false)
    },
    keyboard,
  )

  // Any top-level row can be dragged: onto a module section that takes drops (Pinned) or the
  // stage's split zones. Disabled while searching: a drop order built from a filtered list would drop pins.
  const canDrag = !query.trim()
  const endDrag = () => {
    if (dragId) setDragged(dragId)
    setDragId(null)
    endChatDrag()
  }

  // Collapsed parent ids. Default-expanded: a parent shows its baby chats unless
  // the user has folded it.
  const [collapsed, setCollapsed] = useState<Set<string>>(() => new Set())
  const toggleCollapse = (id: string) =>
    setCollapsed((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  // Section and group folds live in one store (lib/sidebarFold), shared with module renderers.
  const folds = useSidebarFolds()

  // Locate unfolds whatever hides the open chat's row — the filter, its section, its parents — then
  // glides the list to centre it and flashes it. The button shows only while that row is out of view.
  // The open chat's home row, not a copy of it elsewhere.
  const activeRow = () => {
    const rows = rowEls().filter((a) => a.dataset.chatRow === chatId)
    return rows.find((a) => !a.closest('[data-copies]')) ?? rows[0]
  }
  const [activeHidden, setActiveHidden] = useState(false)
  const activeIsHidden = () => {
    const list = listRef.current
    const row = activeRow()
    if (!activeChat || !list || !row) return !!activeChat
    const r = row.getBoundingClientRect()
    const l = list.getBoundingClientRect()
    return r.top < l.top || r.bottom > l.bottom
  }
  const measureActive = () => {
    const list = listRef.current
    const row = activeRow()
    let hidden = !!activeChat
    if (activeChat && list && row) {
      const r = row.getBoundingClientRect()
      const l = list.getBoundingClientRect()
      hidden = r.top < l.top || r.bottom > l.bottom
    }
    setActiveHidden(hidden)
  }
  const remeasure = useEffectEvent(measureActive)
  useLayoutEffect(() => {
    remeasure()
  }, [chatId, activeChat, shownSections, collapsed, folds, allAsks])
  useEffect(() => {
    const list = listRef.current
    const content = listContentRef.current
    if (!list || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(() => remeasure())
    observer.observe(list)
    if (content) observer.observe(content)
    return () => observer.disconnect()
  }, [])
  const [locateTick, setLocateTick] = useState(0)
  // The server always locates the open chat: its section, the rows to reach it and its parents.
  const located = view?.located
  const locate = () => {
    if (!activeChat || located?.chatId !== activeChat.id) return
    const parents = located.ancestors ?? []
    if (parents.some((id) => collapsed.has(id)))
      setCollapsed((prev) => new Set([...prev].filter((id) => !parents.includes(id))))
    setQuery('')
    unfilter()
    const section = view?.sections.find((s) => s.id === located.section)
    if (section) {
      if (!sidebarFoldOpen(section.id, !section.fold)) setSidebarFold(section.id, true, !section.fold)
      const at = section.groups.findIndex((g) => g.chats.some((c) => c.id === located.rootId))
      const g = section.groups[at]
      if (g?.key && !sidebarFoldOpen(groupFoldKey(section, g.key), at === 0)) setSidebarFold(groupFoldKey(section, g.key), true, at === 0)
      if (section.id === 'needs-you' && (g?.chats.findIndex((c) => c.id === located.rootId) ?? 0) >= MAX_ASKS) setAllAsks(true)
    }
    setLocateTick((t) => t + 1)
  }
  const reveal = useEffectEvent(() => {
    const list = listRef.current
    const row = activeRow()
    if (!list || !row) return
    const r = row.getBoundingClientRect()
    const l = list.getBoundingClientRect()
    glideBy(list, r.top + r.height / 2 - (l.top + list.clientHeight / 2))
    row.focus({ preventScroll: true })
    const box = row.closest<HTMLElement>('[data-part="chat-row"]') ?? row
    box.classList.remove('rd-locate-flash')
    void box.offsetWidth
    box.classList.add('rd-locate-flash')
    box.addEventListener('animationend', () => box.classList.remove('rd-locate-flash'), { once: true })
  })
  useEffect(() => {
    if (locateTick) reveal()
  }, [locateTick])
  // A chat opened from outside the list (⌘K, Inbox, a link) can land out of view, so locate it.
  const seenChatId = useRef(chatId)
  const locateIfOpenedElsewhere = () => {
    if (!activeChat || located?.chatId !== activeChat.id || seenChatId.current === chatId) return
    seenChatId.current = chatId
    if (activeIsHidden()) locate()
  }
  const locateOnOpen = useEffectEvent(locateIfOpenedElsewhere)
  useEffect(() => {
    const frame = requestAnimationFrame(locateOnOpen)
    return () => cancelAnimationFrame(frame)
  }, [chatId, activeChat, located])

  const rowCtx: RowCtx = {
    actionsFor,
    canHover,
    slideActions,
    renamingId,
    onRenamed,
    selected: selectedSet,
    onSelect: toggleSelect,
    onSwiped: swipeHint ? hideSwipeHint : undefined,
    filtering: !!query.trim(),
  }
  const renderBranchAs = (
    c: Chat,
    { ask, waitLine, drop }: { ask?: React.ReactNode; waitLine?: boolean; drop?: SidebarRowDrop } = {},
  ) => {
    return (
      <DraggableRow
        key={c.id}
        draggable={canDrag && renamingId !== c.id}
        dragging={dragId === c.id}
        insertBefore={!!drop?.insertBefore}
        onDragStart={() => {
          setDragId(c.id)
          startChatDrag(
            chatRouteId(c),
            c.title ||
              (isOwnChat(c, sessionFor(c)) ? sessionFor(c)?.summary : undefined) ||
              c.preview ||
              c.vessel ||
              'Chat',
          )
        }}
        onDragEnd={endDrag}
        onDragOver={drop?.onDragOver}
        onDrop={drop?.onDrop}
      >
        <ChatBranch
          chat={c}
          depth={0}
          activeId={chatId}
          unsentIds={unsentIds}
          childrenByParent={childrenByParent}
          collapsed={collapsed}
          onToggle={toggleCollapse}
          sessionFor={sessionFor}
          onNavigate={onNavigate}
          ctx={rowCtx}
          compact={compact}
          viewerEmail={viewer?.email}
          ask={ask}
          waitLine={waitLine}
        />
      </DraggableRow>
    )
  }

  const titles = new Map((view?.sections ?? []).map((s) => [s.id, s.title]))
  // A section a module renders (Pinned), else core's own look for it.
  const sectionView = (section: SidebarServerSection) => {
    const chats = section.groups.flatMap((g) => g.chats)
    const showMore = section.more ? () => showMoreRows(section.id, chats.length, section.page) : undefined
    const renderer = section.render ? sidebarRenderer(section.render) : undefined
    if (renderer) {
      const fallback = <SectionView key={section.id} section={section} query={query} renderRow={(c, o) => renderBranchAs(c, o)} showMore={showMore} titles={titles} />
      return (
        <SlotBoundary key={section.id} moduleId={renderer.id} slot="sidebarRenderers" fallback={fallback}>
          <RendererView
            Renderer={renderer.Renderer}
            section={section}
            chats={chats}
            renderRow={(c, drop) => renderBranchAs(c, { drop })}
            dragId={dragId}
            endDrag={endDrag}
            query={query}
            showMore={showMore}
          />
        </SlotBoundary>
      )
    }
    if (section.id === 'needs-you') {
      if (chats.length === 0 && !section.showEmpty) return null
      return (
        <div key={section.id} className="mb-2" data-part="needs-you">
          <div data-part="chat-section" className="flex w-full items-center gap-1 px-2 py-1.5 type-label text-status-waiting">
            <span className="ml-[3px] mr-[3px] size-1.5 flex-none rounded-full bg-status-waiting" />
            <span className="flex-1 text-left">{section.title}</span>
            <span className="flex-none rounded bg-status-waiting/15 px-1.5 type-meta">{section.total}</span>
          </div>
          {chats.length === 0 ? (
            <p className="px-3 pb-1 type-meta text-text-faint">Nothing waits on you.</p>
          ) : (
            <div className="overflow-hidden rounded-lg border border-status-waiting/30 bg-status-waiting/5">
              {(allAsks ? chats : chats.slice(0, MAX_ASKS)).map((c, i) => (
                <div key={c.id} className={cn(i > 0 && 'border-t border-status-waiting/20')}>
                  {renderBranchAs(c, { ask: <NeedsYouAsk chat={c} onNavigate={onNavigate} full={i === 0} /> })}
                </div>
              ))}
              {chats.length > MAX_ASKS && (
                <button
                  type="button"
                  onClick={() => setAllAsks((v) => !v)}
                  className="w-full border-t border-status-waiting/20 px-3 py-1 text-left type-meta font-medium text-status-waiting hover:bg-status-waiting/10"
                >
                  {allAsks ? 'Show fewer' : `+${section.total - MAX_ASKS} more waiting`}
                </button>
              )}
            </div>
          )}
        </div>
      )
    }
    return <SectionView key={section.id} section={section} query={query} renderRow={(c, o) => renderBranchAs(c, o)} showMore={showMore} titles={titles} />
  }

  return (
    <>
      {controlledQuery !== undefined && filtering && (
        <div className="px-3 pb-1.5 pt-1">
          <div className="relative">
            <SearchIcon size={14} aria-hidden className={cn('pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-text-faint', searching && 'animate-spin')} />
            <input
              autoFocus
              value={keyQuery}
              onChange={(e) => setKeyQuery(e.target.value)}
              onBlur={() => !keyQuery && setFiltering(false)}
              onKeyDown={(e) => {
                const rows = rowEls()
                if (e.key === 'Enter') {
                  rows[0]?.click()
                  unfilter()
                } else if (e.key === 'ArrowDown') focusRow(rows[0])
                else if (e.key === 'Escape') {
                  unfilter()
                  focusRow(rows.find((a) => a.dataset.chatRow === chatId))
                } else return
                e.preventDefault()
              }}
              placeholder="Filter chats · ⏎ opens the top one"
              aria-label="Filter chats"
              autoComplete="off"
              spellCheck={false}
              className="w-full rounded-lg border border-border-focus bg-surface-inset py-1.5 pl-7 pr-2 type-body text-text-strong placeholder:text-text-faint focus:outline-none"
            />
          </div>
        </div>
      )}
      {controlledQuery === undefined && (
        <div className="px-3 py-2.5">
          <div className="relative">
            <SearchIcon size={14} aria-hidden className={cn('pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-text-faint', searching && 'animate-spin')} />
            <input
              ref={searchRef}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Search chats"
              aria-busy={searching}
              autoComplete="off"
              spellCheck={false}
              className="w-full rounded-lg border border-border-hairline bg-surface-inset py-1.5 pl-7 pr-2 type-body text-text-strong placeholder:text-text-faint focus:border-border-focus focus:outline-none"
            />
          </div>
          {query.trim().length >= 2 && (
            <div className="mt-1.5 flex items-center gap-1 pl-0.5 type-meta">
              {(
                [
                  [false, 'My chats'],
                  [true, 'Everyone'],
                ] as const
              ).map(([scope, label]) => (
                <button
                  key={label}
                  onClick={() => setTeamScope(scope)}
                  aria-pressed={teamScope === scope}
                  className={cn(
                    'rounded px-1.5 py-0.5',
                    teamScope === scope
                      ? 'bg-surface-inset text-text-body'
                      : 'text-text-faint hover:text-text-body',
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
          )}
        </div>
      )}

      <div className="relative flex min-h-0 flex-1 flex-col">
      <div
        ref={listRef}
        data-keyscope={LIST_SCOPE}
        {...listProps}
        onScroll={measureActive}
        className="scroll min-h-0 flex-1 overflow-y-auto px-2 pb-2"
      >
        <div ref={listContentRef}>
        {shownSections.every((sec) => sec.total === 0 && sec.groups.every((g) => g.chats.length === 0) && !sec.showEmpty) && !dragId && inTranscripts.length === 0 ? (
          <p className="px-3 py-6 text-center type-body text-text-faint">
            {!view ? 'Loading chats…' : !query ? 'No chats yet' : searching ? 'Searching transcripts…' : 'No matching chats'}
          </p>
        ) : (
          <>
            {coarse && swipeHint && (
              <div className="mx-1 mb-2 flex items-center gap-2 rounded-lg bg-surface-inset py-1.5 pl-3 pr-1 type-meta text-text-muted">
                <span className="flex-1">Swipe a chat: ← done · pin →. Hold it for more.</span>
                <button type="button" aria-label="Got it" onClick={hideSwipeHint} className="rounded p-1 hover:bg-surface-hover">
                  <X size={13} />
                </button>
              </div>
            )}
            {shownSections.map(sectionView)}
            {inTranscripts.length > 0 && (
              <div className="mb-2">
                <div className="flex items-center gap-1 px-2 py-1.5 type-label text-text-faint">
                  <span className="flex-1 text-left">In transcripts</span>
                  <span className="flex-none rounded bg-surface-inset px-1.5 type-meta">
                    {inTranscripts.length}
                  </span>
                </div>
                {inTranscripts.map((hit) => (
                  <TranscriptHit key={hit.id} hit={hit} onNavigate={onNavigate} />
                ))}
              </div>
            )}
          </>
        )}
        </div>
        {selectedChats().length > 0 && (
          <SelectionBar
            count={selectedChats().length}
            onDone={bulkThen(bulk.done)}
            onRead={bulkThen(bulk.read)}
            extra={bulkExtra}
            onExtra={(a) => bulkThen(() => a.run(selectedChats()))()}
            onShare={(u) => bulkThen(() => bulk.share(u))()}
            sharedOnly={selectedChats().every((c) => c.ownerEmail)}
            onDelete={bulkThen(bulk.delete)}
            onClear={clearSelection}
          />
        )}
      </div>
      {activeChat && activeHidden && selected.length === 0 && (
        <button
          type="button"
          onClick={locate}
          title="Scroll the list to the open chat"
          className="absolute bottom-3 left-1/2 z-10 flex -translate-x-1/2 items-center gap-1.5 rounded-full border border-border-hairline bg-surface-card px-3 py-1.5 type-ui font-medium text-text-body shadow-md hover:border-border-strong hover:text-text-strong"
        >
          <LocateFixed size={13} className="flex-none" />
          Locate chat
        </button>
      )}
      </div>
      <ChatActionPalette
        chat={paletteChat}
        title={paletteChat ? chatTitle(paletteChat) : ''}
        actions={paletteChat ? actionsFor(paletteChat, isTop(paletteChat)) : []}
        onOpenChange={(open) => !open && setPaletteFor(undefined)}
      />
    </>
  )
}

// What a row needs from the list to act: its actions, and the list's rename and selection state.
interface RowCtx {
  actionsFor: (c: Chat, top: boolean) => RowAction[]
  canHover: boolean
  slideActions: boolean
  renamingId?: string
  onRenamed: (c: Chat, title?: string) => void
  selected: Set<string>
  onSelect: (id: string, range: boolean) => void
  onSwiped?: () => void
  filtering: boolean
}

// A chat's own title, else (for a chat that owns its vessel) the vessel's live summary, else its
// first message. An extra session's shared summary isn't this chat's, so it's skipped.
function chatTitle(c: Chat): string {
  return c.title || (isOwnChat(c, c.live) ? c.live?.summary : undefined) || c.preview || c.vessel || 'New chat'
}

// In the parent-collapse set while a fleet's Done folder is OPEN; the folder starts folded.
const DONE_FOLDER = ' done-folder:'
// A fleet folds its finished subchats once this many are done; a folder of one saves no row.
const DONE_FOLDER_MIN = 2

function TranscriptHit({ hit, onNavigate }: { hit: ChatSearchResult; onNavigate?: () => void }) {
  return (
    <Link
      to={`/chat/${chatRouteId(hit)}`}
      onClick={onNavigate}
      className="block rounded-lg px-2 py-1.5 hover:bg-surface-hover"
    >
      <div className="flex items-center gap-1.5">
        {hit.ownerEmail && <Avatar email={hit.ownerEmail} sizePx={14} />}
        <span className="truncate type-ui text-text-strong">{hit.title || hit.vessel || 'Untitled chat'}</span>
        {hit.lastActive && (
          <span className="ml-auto flex-none type-meta text-text-faint">{timeAgo(hit.lastActive)}</span>
        )}
      </div>
      {hit.snippet && <Snippet text={hit.snippet} />}
    </Link>
  )
}

// Splits ts_headline << >> delimiters into <mark> without dangerouslySetInnerHTML.
function Snippet({ text }: { text: string }) {
  const parts = text.split(/<<|>>/)
  return (
    <p className="mt-0.5 line-clamp-2 type-meta text-text-faint">
      {parts.map((part, i) =>
        i % 2 === 1 ? (
          <mark key={i} className="bg-transparent font-semibold text-text-body">
            {part}
          </mark>
        ) : (
          <span key={i}>{part}</span>
        ),
      )}
    </p>
  )
}

const MAX_ASKS = 3

// A selected row's fill, stronger than the open chat's so the two read apart.
const PICKED = 'bg-primary/20'

// NeedsYouAsk quotes what a lifted chat waits on and opens it; answering takes the chat's context,
// so nothing is answered from the sidebar. The first ask gets two lines, the rest one.
function NeedsYouAsk({ chat, onNavigate, full }: { chat: Chat; onNavigate?: () => void; full: boolean }) {
  if (!chat.stateReason) return null
  return (
    <Link
      to={`/chat/${chatRouteId(chat)}`}
      onClick={onNavigate}
      draggable={false}
      className={cn(
        '-mt-1 block pl-[34px] pr-3 type-ui hover:text-text-strong',
        full ? 'pb-2 text-text-strong' : 'pb-1.5 text-text-body',
      )}
    >
      {/* Clamped inside the padding: a clamped box paints its third line into its own padding. */}
      <span className={cn('block border-l-2 border-status-waiting/50 pl-2', full ? 'line-clamp-2' : 'truncate')}>“{stateReasonLabel(chat.stateReason)}”</span>
    </Link>
  )
}

// DraggableRow wraps a top-level sidebar branch with native drag-and-drop for the Pinned section:
// every branch is a drag source, pinned ones also take the gap-targeting over/drop handlers.
function DraggableRow({
  draggable,
  dragging,
  insertBefore,
  onDragStart,
  onDragEnd,
  onDragOver,
  onDrop,
  children,
}: {
  draggable: boolean
  dragging: boolean
  insertBefore: boolean
  onDragStart: () => void
  onDragEnd: () => void
  onDragOver?: React.DragEventHandler
  onDrop?: React.DragEventHandler
  children: React.ReactNode
}) {
  const started = useRef<ReturnType<typeof setTimeout>>(undefined)
  return (
    <div
      draggable={draggable}
      onDragStart={(e) => {
        e.dataTransfer.effectAllowed = 'move'
        // Firefox only initiates a drag when dataTransfer carries something.
        e.dataTransfer.setData('text/plain', '')
        // A drag unfolds Pinned above the row; Chrome cancels a drag whose source
        // moves during dragstart, so the state change waits a tick.
        started.current = setTimeout(onDragStart)
      }}
      onDragEnd={() => {
        clearTimeout(started.current)
        onDragEnd()
      }}
      onDragOver={onDragOver}
      onDrop={onDrop}
      className={cn('relative', dragging && 'opacity-40')}
    >
      {insertBefore && (
        <div className="pointer-events-none absolute inset-x-1 top-0 h-0.5 rounded-full bg-primary" />
      )}
      {children}
    </div>
  )
}

function ChatBranch({
  chat,
  depth,
  guides = [],
  activeId,
  unsentIds,
  childrenByParent,
  collapsed,
  onToggle,
  sessionFor,
  onNavigate,
  ctx,
  compact,
  viewerEmail,
  ask,
  carded,
  waitLine,
}: {
  chat: Chat
  depth: number
  // Per level down to this row: whether that level's chat has a later sibling, so its line goes on.
  guides?: boolean[]
  activeId?: string
  unsentIds: Set<string>
  childrenByParent: Map<string, Chat[]>
  collapsed: Set<string>
  onToggle: (id: string) => void
  sessionFor: (c: Chat) => Session | undefined
  onNavigate?: () => void
  ctx: RowCtx
  compact?: boolean
  viewerEmail?: string
  // Depth 0 in Needs you: what the chat waits on, drawn under its row and selected with it.
  ask?: React.ReactNode
  // Below a Needs-you chat, so a selected row takes the card's colour.
  carded?: boolean
  // Depth 0 in Waiting: who and what it waits on, drawn under its row.
  waitLine?: boolean
}) {
  const kids = childrenByParent.get(chat.id) ?? []
  const settled = chat.state === 'done' ? [] : kids.filter((k) => subtreeDone(k, childrenByParent))
  const folded = settled.length >= DONE_FOLDER_MIN ? settled : []
  const shownKids = folded.length ? kids.filter((k) => !folded.includes(k)) : kids
  const folderKey = DONE_FOLDER + chat.id
  const folderOpen =
    collapsed.has(folderKey) ||
    ctx.filtering ||
    (!!activeId && folded.some((k) => subtreeSome(k, childrenByParent, (c) => chatRouteId(c) === activeId)))
  const branch = (k: Chat, kidDepth: number, kidGuides: boolean[]) => (
    <ChatBranch
      key={k.id}
      chat={k}
      depth={kidDepth}
      guides={kidGuides}
      activeId={activeId}
      unsentIds={unsentIds}
      childrenByParent={childrenByParent}
      collapsed={collapsed}
      onToggle={onToggle}
      sessionFor={sessionFor}
      onNavigate={onNavigate}
      ctx={ctx}
      compact={compact}
      viewerEmail={viewerEmail}
      carded={carded || lifted}
    />
  )
  const waitingOn = waitLine ? chat.waitingOn : undefined
  const isCollapsed = collapsed.has(chat.id)
  const active = chatRouteId(chat) === activeId
  const lifted = ask !== undefined
  const below = lifted ? (
    // flow-root keeps the ask's -mt-1 inside, so the trunk starts where the row's own line ends.
    <div className="relative flow-root">
      {compact && kids.length > 0 && !isCollapsed && (
        <span
          aria-hidden
          className="pointer-events-none absolute inset-y-0 w-px bg-border-strong"
          style={{ left: glyphX(depth) }}
        />
      )}
      {ask}
    </div>
  ) : waitingOn ? (
    <div className={cn('-mt-1.5 truncate pb-1.5 pr-3 type-meta proportional-nums text-text-faint', compact ? 'pl-[44px]' : 'pl-[52px]')}>
      {waitingOn.who}
      {waitingOn.what ? ` · ${waitingOn.what}` : ''}
    </div>
  ) : undefined
  const row = (
    <ChatRow
      chat={chat}
      session={sessionFor(chat)}
      active={active}
      unsent={unsentIds.has(chat.id)}
      depth={depth}
      guides={guides}
      childCount={kids.length}
      collapsed={isCollapsed}
      onToggle={() => onToggle(chat.id)}
      onNavigate={onNavigate}
      actions={ctx.actionsFor(chat, depth === 0)}
      ctx={ctx}
      compact={compact}
      viewerEmail={viewerEmail}
      lifted={lifted}
      framed={lifted || !!waitingOn}
      carded={carded}
      below={below}
    />
  )
  return (
    <>
      {lifted ? (
        <div
          className={cn(
            'relative',
            BLOCK_CURSOR,
            ctx.selected.has(chat.id) ? cn('rounded-lg', PICKED) : active ? 'bg-status-waiting/20' : 'hover:bg-status-waiting/10',
            compact && active && cn(SELECTED_BAR, 'before:bg-status-waiting'),
          )}
        >
          {row}
        </div>
      ) : waitingOn ? (
        <div
          className={cn(
            'relative rounded-lg',
            BLOCK_CURSOR,
            ctx.selected.has(chat.id) ? PICKED : active ? 'bg-surface-active' : 'hover:bg-surface-hover',
            compact && active && cn(SELECTED_BAR, 'before:bg-accent-live'),
          )}
        >
          {row}
        </div>
      ) : (
        row
      )}
      {!isCollapsed && shownKids.map((k, i) => branch(k, depth + 1, [...guides, i < shownKids.length - 1 || folded.length > 0]))}
      {!isCollapsed && folded.length > 0 && (
        <>
          <button
            type="button"
            data-part="chat-done-folder"
            onClick={() => onToggle(folderKey)}
            aria-expanded={folderOpen}
            style={{ paddingLeft: (compact ? 4 : 10) + (depth + 1) * 14 }}
            className={cn(
              'relative flex w-full items-center rounded-lg pr-2.5 text-left type-ui text-text-faint hover:bg-surface-hover hover:text-text-body',
              compact ? 'gap-1.5 py-2 md:py-1.5' : 'gap-2 py-2.5 md:py-2',
            )}
          >
            {compact && <TreeLines depth={depth + 1} guides={[...guides, false]} expanded={folderOpen} />}
            <span className={cn('flex flex-none items-center justify-center', compact ? 'h-4 w-3' : 'size-4')}>
              <ChevronRight size={compact ? 12 : 13} className={cn('transition-transform', folderOpen && 'rotate-90')} />
            </span>
            <span className="flex size-4 flex-none items-center justify-center">
              <Check size={12} strokeWidth={3} className="text-status-done" />
            </span>
            <span className="flex-1 truncate">Done</span>
            <span className="flex-none rounded bg-surface-inset px-1.5 type-meta text-text-faint">{folded.length}</span>
          </button>
          {folderOpen && folded.map((k, i) => branch(k, depth + 2, [...guides, false, i < folded.length - 1]))}
        </>
      )}
    </>
  )
}

// The x of a depth's glyph follows the compact row's box: 4 + 14·depth padding, the 12px
// chevron, a 6px gap, a 16px slot.
const glyphX = (d: number) => 30 + 14 * d

// The open chat's edge in the compact list. Geometry only: the caller adds its colour.
const SELECTED_BAR = 'before:absolute before:inset-y-1.5 before:left-0 before:w-0.5 before:rounded-full'

// A row with a line under it is one j/k stop: the browser's focus ring moves from the row's link to the
// whole block, or it covers only the top half.
const BLOCK_CURSOR = cn(
  '[&_a[data-chat-row]]:outline-none',
  'has-[a[data-chat-row]:focus-visible]:rounded-lg has-[a[data-chat-row]:focus-visible]:-outline-offset-2',
  'has-[a[data-chat-row]:focus-visible]:[outline:1px_auto]',
  'has-[a[data-chat-row]:focus-visible]:[outline-color:-webkit-focus-ring-color]',
)

// TreeLines draws a compact row's place among its parent's subchats.
function TreeLines({ depth, guides, expanded }: { depth: number; guides: boolean[]; expanded: boolean }) {
  const last = depth > 0 && !guides[depth - 1]
  return (
    <span aria-hidden className="pointer-events-none absolute inset-0">
      {guides.slice(0, -1).map(
        (goesOn, i) =>
          goesOn && <span key={i} className="absolute inset-y-0 w-px bg-border-strong" style={{ left: glyphX(i) }} />,
      )}
      {depth > 0 &&
        (last ? (
          <span
            className="absolute top-0 h-1/2 w-2 rounded-bl-[5px] border-b border-l border-border-strong"
            style={{ left: glyphX(depth - 1) }}
          />
        ) : (
          <>
            <span className="absolute inset-y-0 w-px bg-border-strong" style={{ left: glyphX(depth - 1) }} />
            <span className="absolute top-1/2 h-px w-2 bg-border-strong" style={{ left: glyphX(depth - 1) }} />
          </>
        ))}
      {expanded && (
        <span className="absolute bottom-0 top-[calc(50%+7px)] w-px bg-border-strong" style={{ left: glyphX(depth) }} />
      )}
    </span>
  )
}

function ChatRow({
  chat,
  session,
  active,
  unsent,
  depth,
  guides,
  childCount,
  collapsed,
  onToggle,
  onNavigate,
  actions,
  ctx,
  compact,
  viewerEmail,
  lifted,
  framed,
  carded,
  below,
}: {
  chat: Chat
  session?: Session
  active: boolean
  // A message staged in this chat that the send queue gave up on.
  unsent: boolean
  depth: number
  guides: boolean[]
  childCount: number
  collapsed: boolean
  onToggle: () => void
  onNavigate?: () => void
  actions: RowAction[]
  ctx: RowCtx
  // Denser, with the owner's avatar beside the age on every row.
  compact?: boolean
  viewerEmail?: string
  // In Needs you: the avatar takes the state slot and leaves the age alone on the right.
  lifted?: boolean
  // The caller draws the selection around the row and the line under it.
  framed?: boolean
  carded?: boolean
  // The line the caller draws under the row, inside the row's right-click menu.
  below?: React.ReactNode
}) {
  const agent = agentInfo(session)
  const completed = !!chat.completed
  // The row draws the chat's state as its section does; the session adds only the pod's phase.
  const working = chat.state === 'working'
  const needsInput = chat.state === 'you'
  const done = chat.state === 'done'
  // The last turn ended on a usage limit: marked on the row, not a section of its own.
  const limited = !!session && usageLimited(session, chat.id)
  const sleeping = session?.phase === 'Sleeping'
  const merged = !!chat.prs?.some((pr) => pr.state === 'merged')
  // Compact mode draws state rather than agent tint so idle rows aren't mistaken for needs-you.
  const restColor = !compact
    ? agent.tintVar
    : session?.phase === 'Failed'
      ? 'var(--status-failed)'
      : session?.phase === 'Running'
        ? 'var(--status-running)'
        : 'var(--text-faint)'
  const gone = !session && !!chat.hostGone && !spawning(chat)
  const source = chatSource(chat.source)
  const SourceIcon = source?.Icon
  const waitingOn = unsent ? undefined : chat.waitingOn
  const stateLabel = unsent
    ? 'A message couldn’t be sent'
    : waitingOn
      ? `Waiting on ${waitingOn.who}${waitingOn.what ? `: ${waitingOn.what}` : ''}`
    : done
      ? merged ? 'Done, PR merged' : 'Done'
      : working
        ? 'Working'
        : needsInput
          ? chat.stateReason ? `Needs you: ${stateReasonLabel(chat.stateReason)}` : 'Needs you'
          : limited
            ? 'Usage limit reached'
          : session?.phase === 'Failed'
            ? word('row.failed')
            : sleeping
              ? word('row.sleeping')
              : session?.phase === 'Running'
                ? word('row.running')
                : gone
                  ? word('row.gone')
                  : 'No vessel'
  const dotColor = unsent
    ? 'var(--status-failed)'
    : working
      ? 'var(--accent-live)'
      : needsInput
        ? 'var(--status-waiting)'
        : sleeping
          ? 'var(--status-sleeping)'
          : restColor
  const title = chatTitle(chat)
  const countdown = chatCountdown(chat)
  const rowTitle = unsent
    ? `${title} — a message couldn’t be sent`
    : countdown
      ? `${title} — ${countdown.title}`
      : title
  const hasKids = childCount > 0
  const age = countdown ? timeUntil(countdown.at) : timeAgo(chatTouched(chat))
  const heldUnread = useHeldUnread()
  const unread = !!chat.unread && (!active || heldUnread.has(chat.id))
  const byId = (id: RowAction['id']) => actions.find((a) => a.id === id)
  const quick = actions.filter(isFrequentRowAction)
  const menu = ctx.canHover ? actions.filter((a) => !isFrequentRowAction(a)) : actions
  const [moreOpen, setMoreOpen] = useState(false)
  const [reveal, setReveal] = useState(false)
  const titleRef = useRef<HTMLSpanElement>(null)
  const renaming = ctx.renamingId === chat.id
  const selecting = ctx.selected.size > 0
  const isSelected = ctx.selected.has(chat.id)
  // A swipe right pins, left marks done, far left deletes; a row that can't do one doesn't move for it.
  const swipe = useSwipe((end) => {
    const a = SWIPE_ACTION[end] && byId(SWIPE_ACTION[end])
    if (!a) return
    flash(a.label.replace('…', ''))
    a.run()
    ctx.onSwiped?.()
  }, !renaming)
  const swipeAction = swipe.end && byId(SWIPE_ACTION[swipe.end])
  // A closing menu hands focus back to the row, which would blur the rename it opened or leave the Share dialog.
  const keepRenameFocus = (e: Event) => {
    if (isShareDialogOpen()) e.preventDefault()
    if (!renaming) return
    e.preventDefault()
    focusRename()
  }
  const strip = !renaming && !selecting && quick.length + menu.length > 0
  const stripOpen = strip && (reveal || moreOpen)
  const toggleSelected = (e: React.MouseEvent | React.KeyboardEvent) => {
    e.preventDefault()
    e.stopPropagation()
    ctx.onSelect(chat.id, e.shiftKey)
  }

  const actionStrip = strip && (
    <span
      className={cn(
        // Its 22px buttons sit taller than the title line, so -my-0.5 keeps them from growing the row.
        // A collapsed slide slot still takes the row's flex gap, so a negative margin cancels it.
        '-my-0.5',
        ctx.slideActions
          ? cn(
              SLIDE,
              stripOpen
                ? 'grid-cols-[1fr]'
                : cn('grid-cols-[0fr] group-has-[:focus-visible]:mr-0 group-has-[:focus-visible]:grid-cols-[1fr]', compact ? '-mr-1.5' : '-mr-2'),
            )
          : cn('flex-none', moreOpen ? 'grid' : 'hidden group-hover:grid group-has-[:focus-visible]:grid'),
      )}
    >
      <span className="flex min-w-0 items-center justify-end gap-0.5 overflow-hidden">
        {quick.map((a) => (
          <RowButton key={a.id} label={a.label} onClick={a.run}>
            {a.id === 'read' ? (
              unread ? <MailOpen size={13} /> : <Mail size={13} />
            ) : a.id === 'done' ? (
              completed ? <RotateCcw size={13} /> : <Check size={13} strokeWidth={2.5} />
            ) : a.Icon ? (
              <a.Icon size={13} />
            ) : null}
          </RowButton>
        ))}
        <DropdownMenu
          open={moreOpen}
          onOpenChange={(open) => {
            setMoreOpen(open)
            if (!open) setReveal(false)
          }}
        >
          <DropdownMenuTrigger asChild>
            <RowButton label={`More${keyHint('chat.actions') ? ` (${keyHint('chat.actions')})` : ''}`}>
              <MoreHorizontal size={14} />
            </RowButton>
          </DropdownMenuTrigger>
          {/* React bubbles the portaled menu's clicks up to the Link, which would navigate. */}
          <DropdownMenuContent
            align={ctx.slideActions ? 'start' : 'end'}
            onCloseAutoFocus={keepRenameFocus}
            onClick={(e) => e.stopPropagation()}
            onContextMenu={(e) => {
              e.preventDefault()
              e.stopPropagation()
            }}
          >
            <ChatRowMenu kind="dropdown" chat={chat} actions={menu} />
          </DropdownMenuContent>
        </DropdownMenu>
      </span>
    </span>
  )

  // The collapse chevron is a <span role="button"> because a button inside the <Link>
  // is invalid HTML; its handler must preventDefault or the toggle follows the link.
  const rowEl = (
        <div
          data-part="chat-row"
          {...swipe.handlers}
          className={cn(
            'group relative touch-pan-y',
            framed
              ? undefined
              : carded
                ? isSelected ? cn('rounded-lg', PICKED) : active ? 'bg-status-waiting/20' : 'hover:bg-status-waiting/10'
                : cn(
                    'rounded-lg',
                    isSelected ? PICKED : active ? 'bg-surface-active' : 'hover:bg-surface-hover',
                  ),
            compact && active && !framed && cn(SELECTED_BAR, carded ? 'before:bg-status-waiting' : 'before:bg-accent-live'),
          )}
        >
          {compact && <TreeLines depth={depth} guides={guides} expanded={hasKids && !collapsed} />}
          {swipe.dx !== 0 && (
            <span
              aria-hidden
              className={cn(
                'absolute inset-0 flex items-center rounded-lg px-4 type-ui font-medium text-white',
                swipe.dx > 0 ? 'justify-start' : 'justify-end',
                swipeAction && swipe.end ? SWIPE_TINT[swipe.end] : 'bg-surface-inset',
              )}
            >
              {swipeAction?.label.replace('…', '')}
            </span>
          )}
          <Link
            to={`/chat/${chatRouteId(chat)}`}
            data-chat-row={chatRouteId(chat)}
            data-chat-id={chat.id}
            data-selected={isSelected || undefined}
            title={rowTitle}
            // Anchors are implicitly draggable; opt out so a row drag is handled by
            // the DraggableRow wrapper (pinning) instead of dragging the URL.
            draggable={false}
            onClick={(e) => {
              // Ctrl/⌘-click picks a row, shift-click a range, and a plain click too while chats are selected.
              if (e.button === 0 && !e.altKey && (selecting || e.shiftKey || e.metaKey || e.ctrlKey)) return toggleSelected(e)
              if (e.altKey || e.button !== 0) return
              onNavigate?.()
            }}
            // The buttons slide out only left of the title's first quarter, so the rest of the row,
            // nearest the open chat, stays a plain link.
            onPointerMove={(e) => {
              if (e.pointerType === 'touch' || !strip || !ctx.slideActions) return
              const r = titleRef.current?.getBoundingClientRect()
              if (r) setReveal(e.clientX < r.left + r.width / 4)
            }}
            onPointerLeave={() => setReveal(false)}
            // Shift-click would otherwise also select the titles' text.
            onMouseDown={(e) => e.shiftKey && e.preventDefault()}
            style={{
              paddingLeft: (compact ? 4 : 10) + depth * 14,
              transform: swipe.dx ? `translateX(${swipe.dx}px)` : undefined,
            }}
            className={cn(
              'relative flex w-full items-center rounded-lg pr-2.5 text-left',
              compact ? 'gap-1.5 py-2 md:py-1.5' : 'gap-2 py-2.5 md:py-2',
              swipe.dx !== 0 && 'bg-surface-panel',
            )}
          >
            {hasKids ? (
              <span
                role="button"
                tabIndex={-1}
                aria-label={collapsed ? 'Expand fleet' : 'Collapse fleet'}
                onClick={(e) => {
                  e.preventDefault()
                  e.stopPropagation()
                  onToggle()
                }}
                className={cn(
                  'flex flex-none items-center justify-center rounded text-text-faint hover:text-text-body',
                  compact ? 'h-4 w-3' : 'size-4',
                )}
              >
                <ChevronRight size={compact ? 12 : 13} className={cn('transition-transform', !collapsed && 'rotate-90')} />
              </span>
            ) : (
              <span className={cn('flex-none', compact ? 'w-3' : 'size-4')} />
            )}
            {ctx.slideActions && actionStrip}
            <span
              title={stateLabel}
              className="relative flex size-4 flex-none items-center justify-center"
              style={{ ['--rd-ring' as string]: done ? 'var(--status-done)' : dotColor }}
            >
              {lifted && (chat.ownerEmail || viewerEmail) ? (
                <Avatar
                  email={chat.ownerEmail || viewerEmail}
                  sizePx={16}
                  title={chat.ownerEmail ? `Shared by ${chat.ownerEmail}` : undefined}
                />
              ) : chat.ownerEmail && !compact ? (
                <>
                  <Avatar
                    email={chat.ownerEmail}
                    sizePx={16}
                    title={`Shared by ${chat.ownerEmail}`}
                    className={cn('rd-owner-ring', (working || needsInput) && 'rd-owner-ring-live')}
                  />
                  {done && (
                    <span
                      aria-label="Done"
                      className="absolute -bottom-1 -right-1 flex size-[11px] items-center justify-center rounded-full bg-status-done text-white ring-[1.5px] ring-surface-panel"
                    >
                      <Check size={7} strokeWidth={4} />
                    </span>
                  )}
                </>
              ) : waitingOn ? (
                <Hourglass size={12} className="text-text-muted" aria-label="Waiting on someone else" />
              ) : unsent ? (
                <TriangleAlert
                  size={12}
                  className="text-status-failed"
                  aria-label="A message couldn’t be sent"
                />
              ) : limited && !working && !needsInput && !done ? (
                <Gauge size={12} className="text-status-failed" aria-label="Usage limit reached" />
              ) : done && compact && merged ? (
                <GitMerge size={12} className="text-status-merged" aria-label="Merged" />
              ) : done ? (
                <Check size={12} strokeWidth={3} className="text-status-done" aria-label="Done" />
              ) : compact && gone ? (
                <span aria-label="Archived" className="size-2 rounded-full border border-text-faint" />
              ) : compact && SourceIcon && !working && !needsInput ? (
                <SourceIcon size={12} className="text-text-faint" aria-label={`From ${source.label}`} />
              ) : compact && working ? (
                <span role="img" aria-label="Working" className="rd-sonar" />
              ) : compact && sleeping && !needsInput ? (
                <Moon size={12} className="text-status-sleeping" aria-label={PHASE_LABEL.Sleeping} />
              ) : (
                <span
                  className={cn('size-2 rounded-full', (working || needsInput) && 'animate-pulse')}
                  style={{ background: dotColor }}
                />
              )}
            </span>
            <span
              ref={titleRef}
              className={cn(
                'min-w-0 flex-1 truncate type-ui',
                active ? 'font-medium text-text-strong' : waitingOn ? 'text-text-muted' : 'text-text-body',
                compact && working && 'text-text-strong',
                unread && 'font-semibold text-text-strong',
              )}
            >
              {renaming ? <RenameInput title={title} onDone={(t) => ctx.onRenamed(chat, t)} /> : title}
            </span>
            {hasKids && collapsed && (
              <span className="flex-none rounded bg-surface-inset px-1.5 type-meta text-text-faint">{childCount}</span>
            )}
            {unread && (
              <span
                aria-label="Unread"
                className="size-2 flex-none rounded-full bg-primary"
              />
            )}
            {!ctx.slideActions && actionStrip}
            <span
              className={cn(
                SLIDE,
                !strip
                  ? 'grid-cols-[1fr]'
                  : !ctx.slideActions
                    ? cn('grid-cols-[1fr]', moreOpen ? 'hidden' : 'group-hover:hidden group-has-[:focus-visible]:hidden')
                    : stripOpen
                      ? cn('grid-cols-[0fr]', compact ? '-ml-1.5' : '-ml-2')
                      : cn(
                          'grid-cols-[1fr] group-has-[:focus-visible]:grid-cols-[0fr]',
                          compact ? 'group-has-[:focus-visible]:-ml-1.5' : 'group-has-[:focus-visible]:-ml-2',
                        ),
              )}
            >
            <span className={cn('flex min-w-0 items-center overflow-hidden', compact ? 'gap-1.5' : 'gap-2')}>
            {compact && (
              <>
                {lifted ? null : chat.ownerEmail || viewerEmail ? (
                  <Avatar
                    email={chat.ownerEmail || viewerEmail}
                    sizePx={16}
                    title={chat.ownerEmail ? `Shared by ${chat.ownerEmail}` : undefined}
                    className="flex-none"
                  />
                ) : (
                  <span className="size-4 flex-none" />
                )}
                <span
                  className={cn(
                    'w-6.5 flex-none text-right type-meta',
                    unread ? 'font-semibold text-text-body' : 'text-text-faint',
                  )}
                >
                  {age === 'just now' ? 'now' : age}
                </span>
              </>
            )}
            {!compact && (
              <span
                className={cn(
                  'flex-none type-meta',
                  unread ? 'font-semibold text-text-body' : 'text-text-faint',
                )}
              >
                {age}
              </span>
            )}
            </span>
            </span>
          </Link>
        </div>
  )
  return (
    <ContextMenu>
      <ContextMenuTrigger asChild>
        {below ? (
          <div>
            {rowEl}
            {below}
          </div>
        ) : (
          rowEl
        )}
      </ContextMenuTrigger>
      <ContextMenuContent onCloseAutoFocus={keepRenameFocus}>
        <ChatRowMenu kind="context" chat={chat} actions={menu} />
      </ContextMenuContent>
    </ContextMenu>
  )
}

// A row slot that slides between zero and its content's width; its child needs min-w-0 and overflow-hidden.
const SLIDE = 'grid flex-none transition-[grid-template-columns,margin] duration-150 ease-out motion-reduce:transition-none'

const SWIPE_ACTION: Record<SwipeEnd, RowAction['id']> = { right: 'pin', left: 'done', farLeft: 'delete' }
const SWIPE_TINT: Record<SwipeEnd, string> = { right: 'bg-primary', left: 'bg-status-done', farLeft: 'bg-status-failed' }

// A hover button inside the row's <Link>: a <span role="button">, since a <button> there is invalid
// HTML, and its click must not reach the link.
function RowButton({
  label,
  onClick,
  children,
  ...rest
}: { label: string; onClick?: () => void; children: React.ReactNode } & Omit<React.HTMLAttributes<HTMLSpanElement>, 'onClick'>) {
  return (
    <span
      role="button"
      tabIndex={-1}
      aria-label={label}
      title={label}
      {...rest}
      onClick={(e) => {
        e.preventDefault()
        e.stopPropagation()
        onClick?.()
      }}
      className="flex size-[22px] items-center justify-center rounded text-text-muted hover:bg-surface-inset hover:text-text-strong"
    >
      {children}
    </span>
  )
}

// RenameInput edits a title in its row: Enter or leaving saves, Esc gives up.
function RenameInput({ title, onDone }: { title: string; onDone: (title?: string) => void }) {
  const done = useRef(false)
  const finish = (t?: string) => {
    if (done.current) return
    done.current = true
    onDone(t)
  }
  return (
    <input
      autoFocus
      data-rename
      defaultValue={title}
      aria-label="Chat title"
      onFocus={(e) => e.currentTarget.select()}
      onClick={(e) => {
        e.preventDefault()
        e.stopPropagation()
      }}
      onDoubleClick={(e) => e.stopPropagation()}
      onKeyDown={(e) => {
        if (e.key === 'Enter') finish(e.currentTarget.value)
        else if (e.key === 'Escape') finish()
        else return
        e.preventDefault()
        e.stopPropagation()
      }}
      onBlur={(e) => finish(e.currentTarget.value)}
      className="w-full rounded border border-border-focus bg-surface-card px-1.5 py-0.5 text-text-strong outline-none"
    />
  )
}

// Joins all labels so titled chats remain searchable by preview and vessel name.
function chatMatches(c: Chat, q: string): boolean {
  return [c.title, c.preview, c.vessel].filter(Boolean).join(' ').toLowerCase().includes(q)
}

function subtreeDone(c: Chat, childrenByParent: Map<string, Chat[]>): boolean {
  return c.state === 'done' && (childrenByParent.get(c.id) ?? []).every((k) => subtreeDone(k, childrenByParent))
}

function subtreeSome(c: Chat, childrenByParent: Map<string, Chat[]>, pred: (c: Chat) => boolean): boolean {
  return pred(c) || (childrenByParent.get(c.id) ?? []).some((k) => subtreeSome(k, childrenByParent, pred))
}

// collectSubtree is the chats that leave with c: every sub-chat, or for a shared chat only its owner's.
function collectSubtree(c: Chat, childrenByParent: Map<string, Chat[]>): string[] {
  const kids = (childrenByParent.get(c.id) ?? []).filter((k) => !c.ownerEmail || k.ownerEmail === c.ownerEmail)
  return [c.id, ...kids.flatMap((k) => collectSubtree(k, childrenByParent))]
}

// The rows a row renderer draws for a section: one chat with its nested chats, and what goes under it.
type RenderRow = (c: Chat, o?: { ask?: React.ReactNode; waitLine?: boolean; drop?: SidebarRowDrop }) => React.ReactNode

// How core draws a section its rules name; a section of another id takes the plain look.
const SECTION_LOOK: Record<string, { tone?: string; icon?: React.ReactNode; count?: string; waitLine?: boolean }> = {
  waiting: { icon: <Hourglass size={10} className="flex-none" />, waitLine: true },
  working: {
    tone: 'text-accent-live hover:text-accent-live/80',
    icon: <span className="size-1.5 flex-none rounded-full bg-accent-live" />,
    count: 'bg-accent-live/15 text-accent-live',
  },
  open: { tone: 'text-text-body hover:text-text-strong', icon: <span className="size-1.5 flex-none rounded-full bg-text-faint" /> },
  done: { icon: <Check size={11} className="flex-none" /> },
}

// groupFoldKey is a group's key in the fold store.
function groupFoldKey(section: SidebarServerSection, key: string): string {
  return `group:${section.id}:${key}`
}

// SectionView draws one server section: a foldable header, its groups and a show-more row.
function SectionView({
  section,
  query,
  renderRow,
  showMore,
  titles,
}: {
  section: SidebarServerSection
  query: string
  renderRow: RenderRow
  showMore?: () => void
  titles?: Map<string, string>
}) {
  const [open, toggle] = useSidebarFold(section.id, !section.fold)
  const count = section.groups.reduce((n, g) => n + g.chats.length, 0)
  if (count === 0 && section.total === 0 && !section.showEmpty) return null
  const look = SECTION_LOOK[section.id] ?? {}
  const shown = open || !!query.trim()
  const row = (c: Chat) =>
    renderRow(c, {
      waitLine: look.waitLine,
      ask: section.copies && c.home ? <p className="-mt-1 pb-1 pl-[34px] type-meta text-text-faint">in {titles?.get(c.home) ?? c.home}</p> : undefined,
    })
  return (
    <div className="mb-2" data-section={section.id} data-copies={section.copies || undefined}>
      <button
        data-part="chat-section"
        onClick={toggle}
        aria-expanded={shown}
        className={cn('flex w-full items-center gap-1 px-2 py-1.5 type-label', look.tone ?? 'text-text-faint hover:text-text-body')}
      >
        <ChevronRight size={12} className={cn('flex-none transition-transform', shown && 'rotate-90')} />
        {look.icon}
        <span className="flex-1 text-left">{section.title}</span>
        <span className={cn('flex-none rounded px-1.5 type-meta', look.count ?? 'bg-surface-inset text-text-faint')}>{section.total}</span>
      </button>
      {shown &&
        section.groups.map((g, i) =>
          g.label ? <GroupView key={g.key ?? i} section={section} group={g} first={i === 0} query={query} row={row} /> : <div key={g.key ?? i}>{g.chats.map(row)}</div>,
        )}
      {shown && count === 0 && section.total > 0 && <p className="px-3 py-1 type-meta text-text-faint">Loading…</p>}
      {shown && showMore && (
        <button type="button" onClick={showMore} className="w-full px-3 py-1 text-left type-meta text-text-faint hover:text-text-body">
          Show more · {section.total - count} left
        </button>
      )}
    </div>
  )
}

// GroupView is one group of a section: the first starts open, the rest closed, and a closed one
// comes from the server with its count only.
function GroupView({
  section,
  group,
  first,
  query,
  row,
}: {
  section: SidebarServerSection
  group: SidebarServerSection['groups'][number]
  first: boolean
  query: string
  row: (c: Chat) => React.ReactNode
}) {
  const [open, toggle] = useSidebarFold(groupFoldKey(section, group.key ?? ''), first)
  const shown = open || !!query.trim()
  return (
    <div className="mb-1 pl-2">
      <button
        data-part="chat-section"
        onClick={toggle}
        aria-expanded={shown}
        className="flex w-full items-center gap-1 px-2 py-1 type-meta font-medium text-text-faint hover:text-text-body"
      >
        <ChevronRight size={11} className={cn('flex-none transition-transform', shown && 'rotate-90')} />
        <span className="flex-1 text-left">{group.label}</span>
        <span className="flex-none type-meta">{group.total ?? group.chats.length}</span>
      </button>
      {shown && group.chats.map(row)}
      {shown && group.chats.length === 0 && (group.total ?? 0) > 0 && <p className="px-3 py-1 type-meta text-text-faint">Loading…</p>}
    </div>
  )
}

// RendererView hands a section to the module renderer its rules name, with core's fold for it.
function RendererView({
  Renderer,
  section,
  query,
  ...rest
}: Omit<SidebarRendererProps, 'open' | 'toggle' | 'layout'> & { Renderer: React.ComponentType<SidebarRendererProps> }) {
  const [open, toggle] = useSidebarFold(section.id, !section.fold)
  const layout = section.layout?.available ? section.layout.chats : 'unavailable'
  return <Renderer section={section} query={query} open={open || !!query.trim()} toggle={toggle} layout={layout} {...rest} />
}

// HeldView is the list as drawn: fresh, the read it was drawn from, and the chats acted on during the hold.
interface HeldView {
  fresh?: SidebarResponse
  view?: SidebarResponse
  acted: ReadonlySet<string>
}

const NONE: ReadonlySet<string> = new Set()

// A pointer left resting on the list lets go after this long, so a new ask still rises to the top.
const HOLD_IDLE_MS = 10_000

// useListHold is whether the reader is pointing at the list; spread listProps on it.
function useListHold() {
  const [holding, setHolding] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const point = () => {
    setHolding(true)
    clearTimeout(timer.current)
    timer.current = setTimeout(() => setHolding(false), HOLD_IDLE_MS)
  }
  const leave = (e: React.PointerEvent) => {
    // A finger leaves before its click lands, so a touch lets go by the timer alone.
    if (e.pointerType === 'touch') return
    clearTimeout(timer.current)
    setHolding(false)
  }
  return { holding, listProps: { onPointerEnter: point, onPointerMove: point, onPointerDown: point, onWheel: point, onPointerLeave: leave } }
}

// nestedChildren is each parent's sub-chats in server order; under a query, only those that match
// or hold a match.
function nestedChildren(nested: Chat[], query: string): Map<string, Chat[]> {
  const q = query.trim().toLowerCase()
  const out = new Map<string, Chat[]>()
  for (const c of nested) {
    if (!c.parentChatId) continue
    const kids = out.get(c.parentChatId) ?? []
    kids.push(c)
    out.set(c.parentChatId, kids)
  }
  if (!q) return out
  const visible = (c: Chat): boolean => chatMatches(c, q) || (out.get(c.id) ?? []).some(visible)
  for (const [p, kids] of out) out.set(p, kids.filter(visible))
  return out
}

// filterSections keeps, under a query, the rows that match or hold a match among their sub-chats.
function filterSections(sections: SidebarServerSection[], nested: Chat[], query: string): SidebarServerSection[] {
  const q = query.trim().toLowerCase()
  if (!q) return sections
  const kids = nestedChildren(nested, query)
  const visible = (c: Chat) => chatMatches(c, q) || (kids.get(c.id) ?? []).length > 0
  return sections.map((s) => ({ ...s, groups: s.groups.map((g) => ({ ...g, chats: g.chats.filter(visible) })) }))
}
