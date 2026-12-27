import { useCallback, useEffect, useRef, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { PanelLeftClose, Plus } from 'lucide-react'
import { ChatList } from '@/components/ChatList'
import { setChrome, toggleChrome } from '@/lib/chrome'
import {
  SIDEBAR_COLLAPSE_WIDTH,
  SIDEBAR_MIN_WIDTH,
  resetSidebarWidth,
  setSidebarWidth,
  sidebarMaxWidth,
  useSidebarWidth,
} from '@/lib/sidebarWidth'

// Sidebar is the desktop chat rail: a New-chat button over the shared ChatList
// (search + the caller's chats grouped by day). It's `md:`-only — on mobile the
// chat list takes the whole screen as the Chat tab (see ChatPage) and the rail
// disappears. A layout unmounts it entirely when the reader collapses it.
//
// Its right edge is a sash, VS Code style: drag to resize, drag past
// SIDEBAR_COLLAPSE_WIDTH to collapse the rail entirely, double-click to reset.
// A layout may fill it with its own header, list and footer.
export function Sidebar({ header, footer, children }: { header?: ReactNode; footer?: ReactNode; children?: ReactNode }) {
  const width = useSidebarWidth()
  const asideRef = useRef<HTMLElement>(null)
  const dragging = useRef(false)

  const endDrag = useCallback(() => {
    if (!dragging.current) return
    dragging.current = false
    // The sash steals the page's text selection while it drags, so nothing
    // highlights as the pointer sweeps across the chat rows.
    document.body.style.userSelect = ''
  }, [])

  const onDragMove = useCallback(
    (clientX: number) => {
      const left = asideRef.current?.getBoundingClientRect().left ?? 0
      const next = clientX - left
      if (next < SIDEBAR_COLLAPSE_WIDTH) {
        endDrag()
        setChrome('sidebar', false)
        return
      }
      setSidebarWidth(next)
    },
    [endDrag],
  )

  useEffect(() => {
    const move = (e: PointerEvent) => {
      if (dragging.current) onDragMove(e.clientX)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', endDrag)
    window.addEventListener('pointercancel', endDrag)
    return () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', endDrag)
      window.removeEventListener('pointercancel', endDrag)
      endDrag()
    }
  }, [onDragMove, endDrag])

  return (
    <aside
      ref={asideRef}
      style={{ width }}
      className="relative hidden flex-none flex-col border-r border-border-hairline bg-surface-panel md:flex"
    >
      {header ?? (
        <div className="flex items-center gap-1 px-3 pt-4">
          {/* A real <a> (react-router <Link>) so cmd/ctrl/middle-click open a new
              tab; plain left-click still does SPA navigation to the composer. */}
          <Link
            to="/"
            className="flex min-w-0 flex-1 items-center justify-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-3 py-2.5 type-ui font-medium text-text-body shadow-sm hover:border-border-strong hover:text-text-strong"
          >
            <Plus size={16} /> New chat
          </Link>
          <button
            type="button"
            onClick={() => toggleChrome('sidebar')}
            aria-label="Hide chats (⌘/Ctrl + \)"
            title="Hide chats (⌘/Ctrl + \)"
            className="flex size-9 flex-none items-center justify-center rounded-lg text-text-muted hover:bg-surface-hover hover:text-text-strong"
          >
            <PanelLeftClose size={17} />
          </button>
        </div>
      )}
      {children ?? <ChatList />}
      {footer}
      {/* Keyboard-operable (arrow keys ± 16px, Home resets) so resizing isn't
          mouse-only (WCAG 2.1.1 / 2.5.5). */}
      <div
        role="separator"
        aria-orientation="vertical"
        aria-label="Resize chat sidebar"
        aria-valuenow={width}
        aria-valuemin={SIDEBAR_MIN_WIDTH}
        aria-valuemax={sidebarMaxWidth()}
        tabIndex={0}
        title="Drag to resize · double-click to reset"
        onPointerDown={(e) => {
          if (e.button !== 0) return
          dragging.current = true
          document.body.style.userSelect = 'none'
          e.currentTarget.setPointerCapture?.(e.pointerId)
        }}
        onDoubleClick={resetSidebarWidth}
        onKeyDown={(e) => {
          if (e.key === 'ArrowLeft') setSidebarWidth(width - 16)
          else if (e.key === 'ArrowRight') setSidebarWidth(width + 16)
          else if (e.key === 'Home') resetSidebarWidth()
          else return
          e.preventDefault()
        }}
        className="absolute inset-y-0 -right-1 z-20 w-2 cursor-col-resize after:absolute after:inset-y-0 after:left-1/2 after:w-0.5 after:-translate-x-1/2 after:bg-transparent after:transition-colors hover:after:bg-primary focus:outline-none focus-visible:after:bg-primary"
      />
    </aside>
  )
}
