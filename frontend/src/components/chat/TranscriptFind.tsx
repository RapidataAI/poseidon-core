import { useEffect, useRef, useState, type KeyboardEvent, type RefObject } from 'react'
import { ChevronDown, ChevronUp, Search, X } from 'lucide-react'
import type { Message } from '@/api/types'
import { cursorAt, putCursor, reveal } from '@/lib/cursor'
import { flash, useKeyCommand } from '@/lib/keymap'

const HIGHLIGHT = 'poseidon-find'
const BUTTON = 'flex size-6 flex-none items-center justify-center rounded text-text-muted hover:bg-surface-hover hover:text-text-strong'

// useTranscriptFind is / in the messages pane: a bar that finds text in the loaded messages,
// highlights every hit, and moves the message cursor between the matching messages (n / N).
export function useTranscriptFind(scrollRef: RefObject<HTMLDivElement | null>, messages: Message[], enabled: boolean) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [lit, setLit] = useState(false)
  const [at, setAt] = useState(0)
  const origin = useRef<HTMLElement | null>(null)
  const q = query.trim().toLowerCase()
  const matching = (text: string) => (text ? messages.filter((m) => m.text.toLowerCase().includes(text)).map((m) => m.seq) : [])
  const matches = matching(q)

  const rowOf = (seq: number) =>
    scrollRef.current?.querySelector<HTMLElement>(`[data-cursor="message"][data-seq="${seq}"]`) ?? undefined
  // show makes match i (wrapped) current: the cursor goes onto it, or, while typing, it scrolls into view.
  const show = (list: number[], i: number, focus: boolean) => {
    const el = scrollRef.current
    if (!el || list.length === 0) return
    const n = ((i % list.length) + list.length) % list.length
    const row = rowOf(list[n])
    setAt(n)
    if (row && focus) putCursor(el, row)
    else if (row) reveal(el, row)
  }
  // From the cursor's message: the first match after it (by 1) or before it (by -1).
  const step = (by: 1 | -1) => {
    if (!q) return false
    setLit(true)
    if (matches.length === 0) {
      flash('No match in the loaded messages')
      return
    }
    const seq = Number(scrollRef.current && cursorAt(scrollRef.current)?.dataset.seq)
    let i = Number.isNaN(seq) ? at + by : by > 0 ? matches.findIndex((s) => s > seq) : matches.findLastIndex((s) => s < seq)
    if (i < 0 || i >= matches.length) {
      i = by > 0 ? 0 : matches.length - 1
      flash(by > 0 ? 'Back to the first match' : 'Back to the last match')
    }
    show(matches, i, true)
  }

  useKeyCommand(
    'find.open',
    () => {
      origin.current = scrollRef.current && cursorAt(scrollRef.current)
      setOpen(true)
      setLit(true)
    },
    enabled,
  )
  useKeyCommand('find.next', () => step(1), enabled)
  useKeyCommand('find.prev', () => step(-1), enabled)

  // The CSS Custom Highlight API paints the hits without touching the rendered messages.
  useEffect(() => {
    const el = scrollRef.current
    const registry = typeof CSS !== 'undefined' ? CSS.highlights : undefined
    if (!el || !registry || !lit || !q) return
    const ranges: Range[] = []
    for (const row of el.querySelectorAll('[data-cursor="message"]')) {
      const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT, {
        acceptNode: (n) => (n.parentElement?.closest('[aria-hidden="true"]') ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT),
      })
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        const text = node.textContent?.toLowerCase() ?? ''
        for (let i = text.indexOf(q); i >= 0; i = text.indexOf(q, i + q.length)) {
          const range = new Range()
          range.setStart(node, i)
          range.setEnd(node, i + q.length)
          ranges.push(range)
        }
      }
    }
    registry.set(HIGHLIGHT, new Highlight(...ranges))
    return () => {
      registry.delete(HIGHLIGHT)
    }
  }, [scrollRef, lit, q, messages])

  const close = (keep: boolean) => {
    setOpen(false)
    if (keep) return
    setLit(false)
    if (scrollRef.current && origin.current?.isConnected) putCursor(scrollRef.current, origin.current)
  }
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Escape') close(false)
    else if (e.key === 'Enter' && !e.shiftKey) {
      if (matches.length === 0) flash(q ? 'No match in the loaded messages' : 'Type something to find')
      else {
        show(matches, at, true)
        setOpen(false)
      }
    } else if (e.key === 'ArrowDown' || (e.key === 'Enter' && e.shiftKey)) show(matches, at + (e.key === 'ArrowDown' ? 1 : -1), false)
    else if (e.key === 'ArrowUp') show(matches, at - 1, false)
    else return
    e.preventDefault()
  }
  const onChange = (value: string) => {
    setQuery(value)
    const list = matching(value.trim().toLowerCase())
    const from = Number(origin.current?.dataset.seq)
    const first = Number.isNaN(from) ? list.length - 1 : list.findIndex((s) => s >= from)
    show(list, first < 0 ? list.length - 1 : first, false)
  }

  const bar = open ? (
    <div
      role="search"
      data-part="find-bar"
      className="absolute right-4 top-2 z-20 flex max-w-[calc(100%-2rem)] items-center gap-1 rounded-lg border border-border-hairline bg-surface-panel py-1 pl-2 pr-1 shadow-lg"
    >
      <Search size={13} className="flex-none text-text-faint" />
      <input
        autoFocus
        value={query}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={onKeyDown}
        onFocus={(e) => e.target.select()}
        placeholder="Find in this chat"
        aria-label="Find in this chat"
        spellCheck={false}
        className="w-44 min-w-0 bg-transparent px-1 type-ui text-text-strong placeholder:text-text-faint focus:outline-none"
      />
      <span className="flex-none px-1 type-meta text-text-faint">
        {q ? (matches.length ? `${at + 1} of ${matches.length}` : 'No match') : '⏎ go · Esc cancel'}
      </span>
      <button type="button" aria-label="Previous match" title="Previous match" onClick={() => show(matches, at - 1, false)} className={BUTTON}>
        <ChevronUp size={14} />
      </button>
      <button type="button" aria-label="Next match" title="Next match" onClick={() => show(matches, at + 1, false)} className={BUTTON}>
        <ChevronDown size={14} />
      </button>
      <button type="button" aria-label="Close find" title="Close find" onClick={() => close(false)} className={BUTTON}>
        <X size={14} />
      </button>
    </div>
  ) : null

  // clear drops the highlights; false when there were none, so Esc can take the cursor off instead.
  const clear = () => {
    if (!lit) return false
    setLit(false)
    return true
  }
  return { bar, clear }
}
