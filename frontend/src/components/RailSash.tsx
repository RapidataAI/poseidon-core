import { useRef } from 'react'
import type { RailSide, RailSize } from '@/lib/railWidth'
import { ls } from '@/lib/storage'
import { cn } from '@/lib/utils'

// RailSash is a rail's inner edge: drag or arrow keys resize it, double-click resets it. The rail
// never takes more than 70% of the row both sit in, so the page beside it stays readable.
export function RailSash({
  size,
  width,
  onWidth,
  side,
  label,
  className,
}: {
  size: RailSize
  width: number
  onWidth: (px: number) => void
  side: RailSide
  label: string
  className?: string
}) {
  const dragging = useRef(false)
  const grow = side === 'right' ? 'ArrowLeft' : 'ArrowRight'
  const set = (px: number, row: HTMLElement | null) => {
    const max = (row?.getBoundingClientRect().width ?? Infinity) * 0.7
    const next = Math.round(Math.max(size.min, Math.min(max, px)))
    onWidth(next)
    ls.set(size.key, String(next))
  }
  return (
    <div
      role="separator"
      aria-orientation="vertical"
      aria-label={label}
      aria-valuenow={width}
      aria-valuemin={size.min}
      tabIndex={0}
      title="Drag to resize · double-click to reset"
      onPointerDown={(e) => {
        if (e.button !== 0) return
        dragging.current = true
        document.body.style.userSelect = 'none'
        e.currentTarget.setPointerCapture?.(e.pointerId)
      }}
      onPointerMove={(e) => {
        if (!dragging.current) return
        const row = e.currentTarget.parentElement
        const box = row?.getBoundingClientRect()
        set(side === 'right' ? (box?.right ?? 0) - e.clientX : e.clientX - (box?.left ?? 0), row)
      }}
      onPointerUp={() => {
        dragging.current = false
        document.body.style.userSelect = ''
      }}
      onLostPointerCapture={() => {
        dragging.current = false
        document.body.style.userSelect = ''
      }}
      onDoubleClick={(e) => set(size.initial, e.currentTarget.parentElement)}
      onKeyDown={(e) => {
        if (e.key === grow) set(width + 16, e.currentTarget.parentElement)
        else if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') set(width - 16, e.currentTarget.parentElement)
        else if (e.key === 'Home') set(size.initial, e.currentTarget.parentElement)
        else return
        e.preventDefault()
      }}
      className={cn(
        'relative w-px flex-none cursor-col-resize bg-border-hairline transition-colors after:absolute after:inset-y-0 after:-inset-x-1 hover:bg-primary focus:outline-none focus-visible:bg-primary',
        className,
      )}
    />
  )
}
