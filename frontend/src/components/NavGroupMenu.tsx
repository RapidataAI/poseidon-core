import { useEffect, useRef } from 'react'
import { Link } from 'react-router-dom'
import { Popover, PopoverAnchor, PopoverContent } from '@/components/ui/popover'
import { NavCount } from '@/components/NavCount'
import { markNavVia } from '@/telemetry/routeSpans'
import type { NavBadge } from '@/lib/navBadges'
import type { NavMenuVia } from '@/lib/navMenus'
import type { NavTab, NavTabId } from '@/lib/navTabs'

// NavGroupMenu lists a group's destinations under its top-bar entry. It is a
// controlled, non-modal Radix popover anchored to the entry rather than triggered
// by it: a click on a group must always navigate to its first destination, and
// the hover timer in lib/navMenus decides when the list shows.
//
// A list the pointer opened must not take focus from wherever the reader was
// typing, so only a list opened from the keyboard moves focus into it (and back
// to the entry when it closes). The content renders in a portal, so the
// sideways-scrolling rail cannot clip it.
export function NavGroupMenu({
  open,
  via,
  contentId,
  labelledBy,
  tabs,
  badges,
  onOpenChange,
  onPointerEnter,
  onPointerLeave,
  onCloseFocus,
  side = 'bottom',
  children,
}: {
  open: boolean
  via: NavMenuVia
  contentId: string
  labelledBy: string
  tabs: NavTab[]
  badges: Partial<Record<NavTabId, NavBadge>>
  onOpenChange: (open: boolean) => void
  onPointerEnter: () => void
  onPointerLeave: () => void
  onCloseFocus: () => void
  // Which side of the entry the list opens on: below a top bar, beside a vertical rail.
  side?: 'bottom' | 'right'
  children: React.ReactNode
}) {
  const listRef = useRef<HTMLUListElement>(null)
  const links = () => Array.from(listRef.current?.querySelectorAll<HTMLAnchorElement>('a') ?? [])

  // ArrowDown on a group whose menu the pointer already opened keeps the popover
  // mounted, so its open-focus never runs again; move focus in here instead.
  useEffect(() => {
    if (open && via === 'keyboard') listRef.current?.querySelector('a')?.focus()
  }, [open, via])

  const onKeyDown = (e: React.KeyboardEvent) => {
    const all = links()
    const at = all.indexOf(document.activeElement as HTMLAnchorElement)
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key]
    if (step !== undefined) {
      e.preventDefault()
      all[(at + step + all.length) % all.length]?.focus()
    } else if (e.key === 'Home' || e.key === 'End') {
      e.preventDefault()
      all[e.key === 'Home' ? 0 : all.length - 1]?.focus()
    }
  }

  return (
    <Popover open={open} onOpenChange={onOpenChange}>
      <PopoverAnchor asChild>
        <span className="flex flex-none snap-start">{children}</span>
      </PopoverAnchor>
      <PopoverContent
        id={contentId}
        role="group"
        aria-labelledby={labelledBy}
        side={side}
        align="start"
        sideOffset={6}
        onPointerEnter={onPointerEnter}
        onPointerLeave={onPointerLeave}
        onKeyDown={onKeyDown}
        onOpenAutoFocus={(e) => {
          e.preventDefault()
          if (via === 'keyboard') links()[0]?.focus()
        }}
        onCloseAutoFocus={(e) => {
          e.preventDefault()
          // Only when focus went down with the list (Esc); never pull it back from where the reader moved it.
          const at = document.activeElement
          if (via === 'keyboard' && (at === null || at === document.body)) onCloseFocus()
        }}
        className="w-auto min-w-52 rounded-lg border-border-strong bg-surface-panel p-1 text-text-body shadow-lg"
      >
        <ul ref={listRef} className="flex flex-col">
          {tabs.map((tab) => {
            const Icon = tab.icon
            return (
              <li key={tab.id}>
                <Link
                  to={tab.path}
                  onClick={() => {
                    markNavVia('menu')
                    onOpenChange(false)
                  }}
                  className="flex items-center gap-2.5 rounded-md px-2.5 py-1.5 type-ui font-medium text-text-body outline-none hover:bg-surface-hover hover:text-text-strong focus-visible:bg-surface-hover focus-visible:text-text-strong focus-visible:ring-2 focus-visible:ring-ring"
                >
                  <Icon size={15} className="flex-none text-text-muted" />
                  <span className="flex-1">{tab.label}</span>
                  <NavCount {...badges[tab.id]} />
                </Link>
              </li>
            )
          })}
        </ul>
      </PopoverContent>
    </Popover>
  )
}
