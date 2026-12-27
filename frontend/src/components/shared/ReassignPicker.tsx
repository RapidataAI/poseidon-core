import { useEffect, useMemo, useRef, useState } from 'react'
import { Check, Search } from 'lucide-react'
import { useReassign, useUsers } from '@/api/hooks'
import type { UserSummary } from '@/api/types'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Avatar } from '@/components/Avatar'
import { cn } from '@/lib/utils'

// ReassignPicker turns a card's owner avatar into the reassign affordance: click
// the bubble and a searchable list of every Poseidon user drops down. The list
// is keyboard-driven (↑/↓ to move, Enter to pick, Esc to close) and filters as
// you type. Picking a teammate hands the session to them; picking the current
// owner is a no-op. `children` is the trigger element (the avatar or an
// "assign owner" placeholder). A card with a vessel reassigns by vessel name
// (which also re-points execution identity); a vessel-less card (a board draft
// or import) is handed to its caller's onReassignItem instead.
export function ReassignPicker({
  name,
  onReassignItem,
  currentEmail,
  children,
  align = 'end',
  placeholder = 'Reassign to…',
  modal = false,
}: {
  // Vessel name to reassign; null when the card has no vessel yet.
  name: string | null
  // Reassigns a card that has no vessel. When both are set the vessel path wins;
  // when neither is set the picker is disabled.
  onReassignItem?: (userId: string, displayName: string) => void
  // Current owner's email, so the list can mark them and skip a redundant write.
  currentEmail?: string | null
  children: React.ReactNode
  align?: 'start' | 'center' | 'end'
  // The search box's hint, for a picker that chooses someone rather than reassigning.
  placeholder?: string
  // Inside a modal dialog the list only scrolls when the popover is modal too.
  modal?: boolean
}) {
  const [open, setOpen] = useState(false)
  const { data: users = [] } = useUsers()
  const reassign = useReassign()
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const listRef = useRef<HTMLDivElement>(null)

  const current = (currentEmail ?? '').toLowerCase()

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return users
    return users.filter(
      (u) => u.email.toLowerCase().includes(q) || (u.name ?? '').toLowerCase().includes(q),
    )
  }, [users, query])

  // The filter can shrink under a stale index, so clamp at render rather than
  // chasing it from an effect.
  const activeIdx = filtered.length === 0 ? 0 : Math.min(active, filtered.length - 1)

  // Scroll the highlighted row into view when arrowing past the visible window.
  useEffect(() => {
    const el = listRef.current?.querySelector<HTMLElement>(`[data-idx="${activeIdx}"]`)
    el?.scrollIntoView({ block: 'nearest' })
  }, [activeIdx])

  const choose = (u: UserSummary) => {
    if (u.email.toLowerCase() !== current) {
      if (name) reassign.mutate({ name, userId: u.id })
      else onReassignItem?.(u.id, u.name)
    }
    setOpen(false)
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActive(Math.min(activeIdx + 1, filtered.length - 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActive(Math.max(activeIdx - 1, 0))
    } else if (e.key === 'Enter') {
      e.preventDefault()
      const u = filtered[activeIdx]
      if (u) choose(u)
    }
  }

  return (
    <Popover
      modal={modal}
      open={open}
      onOpenChange={(v) => {
        setOpen(v)
        if (v) {
          setQuery('')
          setActive(0)
        }
      }}
    >
      <PopoverTrigger
        asChild
        disabled={!name && !onReassignItem}
        onClick={(e) => e.stopPropagation()}
        title="Reassign owner"
      >
        {children}
      </PopoverTrigger>
      <PopoverContent
        align={align}
        className="w-64 overflow-hidden p-0"
        onClick={(e) => e.stopPropagation()}
        onKeyDown={onKeyDown}
      >
        <div className="flex items-center gap-2 border-b border-border-hairline px-3 py-2">
          <Search size={13} className="flex-none text-text-faint" />
          <input
            autoFocus
            value={query}
            onChange={(e) => {
              setQuery(e.target.value)
              setActive(0)
            }}
            placeholder={placeholder}
            className="min-w-0 flex-1 bg-transparent type-body text-text-body placeholder:text-text-faint focus:outline-none"
          />
        </div>
        <div ref={listRef} className="scroll max-h-64 overflow-y-auto py-1">
          {filtered.length === 0 ? (
            <div className="px-3 py-4 text-center type-meta text-text-faint">
              {users.length === 0 ? 'No users found' : 'No match'}
            </div>
          ) : (
            filtered.map((u, i) => {
              const isCurrent = u.email.toLowerCase() === current
              return (
                <button
                  key={u.email}
                  data-idx={i}
                  onClick={() => choose(u)}
                  onMouseEnter={() => setActive(i)}
                  className={cn(
                    'flex w-full items-center gap-2.5 px-3 py-1.5 text-left',
                    i === activeIdx ? 'bg-surface-hover' : '',
                  )}
                >
                  <Avatar name={u.name} email={u.email} sizePx={22} />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate type-ui text-text-body">{u.name || u.email}</span>
                    {u.name && (
                      <span className="block truncate type-meta text-text-faint">{u.email}</span>
                    )}
                  </span>
                  {isCurrent && <Check size={14} className="flex-none text-primary" />}
                </button>
              )
            })
          )}
        </div>
      </PopoverContent>
    </Popover>
  )
}
