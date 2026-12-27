import { useCallback, useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import { CornerDownLeft, Keyboard, Loader2, Maximize2, MessageSquare, PanelLeft, Search, Settings, SquarePen, TextSearch } from 'lucide-react'
import { useChatRows, useChatSearch, useUser } from '@/api/hooks'
import type { Chat } from '@/api/types'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { chatRouteId } from '@/lib/chat'
import { toggleChrome, toggleZen } from '@/lib/chrome'
import { timeAgo } from '@/lib/format'
import { keyHint, runCommand } from '@/lib/keymap'
import { usePermittedNav } from '@/lib/navTabs'
import { contributors, paletteContributions } from '@/modules/slots'
import { useDebounced } from '@/lib/useDebounced'
import { cn } from '@/lib/utils'

const NO_MODULES: string[] = []

type Group = 'Chats' | 'In transcripts' | 'Go to' | 'Actions'

interface Item {
  id: string
  group: Group
  label: string
  hint?: string
  icon: ReactNode
  run: () => void
}

const RECENT = 6
const MAX_CHATS = 8
const MAX_HITS = 5

function chatLabel(c: Chat): string {
  return c.title || c.preview || c.vessel || 'Chat'
}

// CommandPalette (⌘K) jumps to any chat, the caller's or a teammate's by transcript, or a page,
// and runs the frame's own commands. The layout that mounts it owns the hotkey.
export function CommandPalette({
  open,
  onOpenChange: setOpen,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const navigate = useNavigate()
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const listRef = useRef<HTMLDivElement>(null)
  const listId = useId()
  const chats = useChatRows()
  const q = query.trim().toLowerCase()
  const settledQuery = useDebounced(open ? query : '')
  const { data: hits = [], isFetching } = useChatSearch(settledQuery, true)
  const searching = open && q.length >= 2 && (isFetching || settledQuery !== query)
  const { tabs: navTabs } = usePermittedNav()
  const hiddenModules = useUser().data?.hiddenModules ?? NO_MODULES

  // Every opening starts blank.
  const onOpenChange = useCallback(
    (next: boolean) => {
      if (!next) {
        setQuery('')
        setActive(0)
      }
      setOpen(next)
    },
    [setOpen],
  )

  const items = useMemo<Item[]>(() => {
    const go = (to: string) => () => {
      onOpenChange(false)
      navigate(to)
    }
    const act = (fn: () => void) => () => {
      onOpenChange(false)
      fn()
    }
    const byRecent = [...chats].sort(
      (a, b) => new Date(b.lastActive || b.createdAt).getTime() - new Date(a.lastActive || a.createdAt).getTime(),
    )
    const local = q
      ? byRecent.filter((c) => [chatLabel(c), c.vessel].filter(Boolean).join(' ').toLowerCase().includes(q)).slice(0, MAX_CHATS)
      : byRecent.slice(0, RECENT)
    const listed = new Set(local.map((c) => c.id))
    const out: Item[] = local.map((c) => ({
      id: `chat:${c.id}`,
      group: 'Chats',
      label: chatLabel(c),
      hint: timeAgo(c.lastActive || c.createdAt),
      icon: <MessageSquare size={15} />,
      run: go(`/chat/${chatRouteId(c)}`),
    }))
    if (q.length >= 2) {
      for (const h of hits.filter((h) => !listed.has(h.id)).slice(0, MAX_HITS)) {
        out.push({
          id: `hit:${h.id}`,
          group: 'In transcripts',
          label: chatLabel(h),
          hint: h.snippet?.replace(/<<|>>/g, '') ?? (h.mine ? 'yours' : h.ownerEmail),
          icon: <TextSearch size={15} />,
          run: go(`/chat/${chatRouteId(h)}`),
        })
      }
    }
    const pages = navTabs.filter((t) => !q || t.label.toLowerCase().includes(q))
    for (const t of q ? pages : []) {
      const Icon = t.icon
      out.push({ id: `tab:${t.id}`, group: 'Go to', label: t.label, icon: <Icon size={15} />, run: go(t.path) })
    }
    const actions: Item[] = [
      { id: 'new', group: 'Actions', label: 'New chat', hint: keyHint('chat.new'), icon: <SquarePen size={15} />, run: go('/') },
      { id: 'sidebar', group: 'Actions', label: 'Show or hide the chat list', hint: keyHint('frame.sidebar'), icon: <PanelLeft size={15} />, run: act(() => toggleChrome('sidebar')) },
      { id: 'zen', group: 'Actions', label: 'Zen mode', hint: keyHint('frame.zen'), icon: <Maximize2 size={15} />, run: act(toggleZen) },
      { id: 'keys', group: 'Actions', label: 'Keyboard shortcuts', hint: keyHint('help.open'), icon: <Keyboard size={15} />, run: act(() => runCommand('help.open')) },
      { id: 'settings', group: 'Actions', label: 'Settings', icon: <Settings size={15} />, run: go('/settings') },
    ]
    out.push(...actions.filter((a) => !q || a.label.toLowerCase().includes(q)))
    for (const a of paletteContributions(contributors().filter((c) => !hiddenModules.includes(c.id)))) {
      if (a.hidden ? q.length < 3 || !a.label.toLowerCase().includes(q) : q && !a.label.toLowerCase().includes(q)) continue
      out.push({ id: `module:${a.id}`, group: 'Actions', label: a.label, hint: keyHint(a.command), icon: <a.Icon size={15} />, run: act(() => runCommand(a.command)) })
    }
    return out
  }, [chats, hits, q, navigate, onOpenChange, navTabs, hiddenModules])

  const current = Math.min(active, Math.max(0, items.length - 1))
  const optionId = (i: number) => `${listId}-${i}`

  useEffect(() => {
    listRef.current?.querySelector(`[data-index="${current}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [current])

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      if (items.length === 0) return
      const step = e.key === 'ArrowDown' ? 1 : -1
      setActive((current + step + items.length) % items.length)
    } else if (e.key === 'Enter') {
      e.preventDefault()
      items[current]?.run()
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        showCloseButton={false}
        className="top-[14%] max-h-[70vh] translate-y-0 grid-rows-[auto_minmax(0,1fr)] gap-0 overflow-hidden p-0 sm:max-w-xl"
      >
        <DialogTitle className="sr-only">Jump to a chat or run a command</DialogTitle>
        <DialogDescription className="sr-only">Type to search chats, transcripts, pages and commands.</DialogDescription>
        <div className="flex items-center gap-2 border-b border-border-hairline px-4">
          {searching ? (
            <Loader2 size={16} aria-label="Searching transcripts" className="flex-none animate-spin text-text-faint" />
          ) : (
            <Search size={16} className="flex-none text-text-faint" />
          )}
          <input
            autoFocus
            value={query}
            onChange={(e) => {
              setQuery(e.target.value)
              setActive(0)
            }}
            onKeyDown={onKeyDown}
            placeholder="Jump to a chat or run a command"
            role="combobox"
            aria-expanded
            aria-busy={searching}
            aria-controls={listId}
            aria-activedescendant={items.length ? optionId(current) : undefined}
            autoComplete="off"
            spellCheck={false}
            className="min-w-0 flex-1 bg-transparent py-3.5 type-body text-text-strong placeholder:text-text-faint focus:outline-none"
          />
          <kbd className="flex-none rounded border border-border-hairline px-1.5 py-0.5 type-code text-text-faint">esc</kbd>
        </div>
        <div ref={listRef} id={listId} role="listbox" aria-label="Results" className="scroll min-h-0 overflow-y-auto p-1.5">
          {items.length === 0 && (
            <p className="px-3 py-6 text-center type-body text-text-faint">{searching ? 'Searching transcripts…' : `Nothing matches “${query}”`}</p>
          )}
          {items.map((item, i) => (
            <div key={item.id}>
              {(i === 0 || items[i - 1].group !== item.group) && (
                <div className="px-2.5 pb-1 pt-2.5 type-label text-text-faint">
                  {q || item.group !== 'Chats' ? item.group : 'Recent chats'}
                </div>
              )}
              <div
                id={optionId(i)}
                role="option"
                aria-selected={i === current}
                data-index={i}
                onMouseMove={() => i !== current && setActive(i)}
                onClick={item.run}
                className={cn(
                  'flex cursor-pointer items-center gap-2.5 rounded-md px-2.5 py-2 type-ui',
                  i === current ? 'bg-surface-active text-text-strong' : 'text-text-body',
                )}
              >
                <span className="flex-none text-text-muted">{item.icon}</span>
                <span className="min-w-0 flex-1 truncate">{item.label}</span>
                {item.hint && <span className="max-w-[40%] flex-none truncate type-meta text-text-faint">{item.hint}</span>}
                {i === current && <CornerDownLeft size={13} className="flex-none text-text-faint" />}
              </div>
            </div>
          ))}
        </div>
      </DialogContent>
    </Dialog>
  )
}
