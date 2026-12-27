import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { CornerDownLeft, Zap } from 'lucide-react'
import type { Chat } from '@/api/types'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { cn } from '@/lib/utils'
import { focusRename, useTransferChat, type RowAction } from './chatRowActions'

interface Item {
  key: string
  label: string
  hint?: string
  danger?: boolean
  // Fills the query instead of closing: picking "Transfer ownership…" asks for a name.
  fill?: string
  run?: () => void
}

// Every word typed has to appear in the label, so "transfer casey" finds "Transfer to Casey".
function matches(label: string, q: string): boolean {
  const l = label.toLowerCase()
  return q.split(/\s+/).every((w) => !w || l.includes(w))
}

// ChatActionPalette (.) runs any of a chat's row actions by typing; a person is just more words.
export function ChatActionPalette({
  chat,
  title,
  actions,
  onOpenChange,
}: {
  chat?: Chat
  title: string
  actions: RowAction[]
  onOpenChange: (open: boolean) => void
}) {
  const open = !!chat
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const listRef = useRef<HTMLDivElement>(null)
  const listId = useId()
  const inputRef = useRef<HTMLInputElement>(null)
  // Rename and Share move focus elsewhere; the closing palette must not take it back.
  const picked = useRef<string>(undefined)
  const q = query.trim().toLowerCase()
  const { users, transfer } = useTransferChat(chat)

  const close = () => {
    setQuery('')
    setActive(0)
    onOpenChange(false)
  }

  const items = useMemo<Item[]>(() => {
    const out: Item[] = []
    for (const a of actions) {
      if (a.id === 'transfer') {
        if (!q) out.push({ key: 'transfer', label: 'Transfer ownership…', hint: 'type a name', fill: 'transfer ' })
        else
          for (const u of users)
            out.push({
              key: `transfer:${u.email}`,
              label: `Transfer to ${u.name || u.email}`,
              hint: u.email,
              run: () => transfer(u.id),
            })
      } else if (a.choices) {
        for (const c of a.choices) out.push({ key: `${a.id}:${c.id}`, label: `${a.label} ${c.label.toLowerCase()}`, hint: c.hint, run: c.run })
      } else out.push({ key: a.id, label: a.label, danger: a.danger, run: a.run })
    }
    return q ? out.filter((i) => matches(i.label, q)) : out
  }, [actions, users, transfer, q])

  const current = Math.min(active, Math.max(0, items.length - 1))
  const optionId = (i: number) => `${listId}-${i}`

  useEffect(() => {
    listRef.current?.querySelector(`[data-index="${current}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [current])

  const pick = (item?: Item) => {
    if (!item) return
    if (item.fill !== undefined) {
      setQuery(item.fill)
      setActive(0)
      inputRef.current?.focus()
      return
    }
    picked.current = item.key
    close()
    item.run?.()
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      if (items.length === 0) return
      setActive((current + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length)
    } else if (e.key === 'Enter') {
      e.preventDefault()
      pick(items[current])
    }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !next && close()}>
      <DialogContent
        showCloseButton={false}
        onCloseAutoFocus={(e) => {
          if (picked.current === 'rename') {
            e.preventDefault()
            focusRename()
          } else if (picked.current === 'share') e.preventDefault()
          picked.current = undefined
        }}
        className="top-[14%] max-h-[70vh] translate-y-0 grid-rows-[auto_auto_minmax(0,1fr)] gap-0 overflow-hidden p-0 sm:max-w-md"
      >
        <DialogTitle className="sr-only">Act on {title}</DialogTitle>
        <DialogDescription className="truncate px-4 pt-3 type-meta text-text-faint">
          Actions for <span className="font-medium text-text-body">{title}</span>
        </DialogDescription>
        <div className="flex items-center gap-2 border-b border-border-hairline px-4">
          <Zap size={15} className="flex-none text-text-faint" />
          <input
            ref={inputRef}
            autoFocus
            value={query}
            onChange={(e) => {
              setQuery(e.target.value)
              setActive(0)
            }}
            onKeyDown={onKeyDown}
            placeholder="Type an action or a name"
            role="combobox"
            aria-expanded
            aria-controls={listId}
            aria-activedescendant={items.length ? optionId(current) : undefined}
            autoComplete="off"
            spellCheck={false}
            className="min-w-0 flex-1 bg-transparent py-3 type-body text-text-strong placeholder:text-text-faint focus:outline-none"
          />
          <kbd className="flex-none rounded border border-border-hairline px-1.5 py-0.5 type-code text-text-faint">esc</kbd>
        </div>
        <div ref={listRef} id={listId} role="listbox" aria-label="Actions" className="scroll min-h-0 overflow-y-auto p-1.5">
          {items.length === 0 && <p className="px-3 py-6 text-center type-body text-text-faint">Nothing matches “{query}”</p>}
          {items.map((item, i) => (
            <div
              key={item.key}
              id={optionId(i)}
              role="option"
              aria-selected={i === current}
              data-index={i}
              onMouseMove={() => i !== current && setActive(i)}
              onClick={() => pick(item)}
              className={cn(
                'flex cursor-pointer items-center gap-2.5 rounded-md px-2.5 py-2 type-ui',
                i === current ? 'bg-surface-active text-text-strong' : 'text-text-body',
                item.danger && 'text-status-failed',
              )}
            >
              <span className="min-w-0 flex-1 truncate">{item.label}</span>
              {item.hint && <span className="max-w-[45%] flex-none truncate type-meta text-text-faint">{item.hint}</span>}
              {i === current && <CornerDownLeft size={13} className="flex-none text-text-faint" />}
            </div>
          ))}
        </div>
      </DialogContent>
    </Dialog>
  )
}
