import { useEffect, useRef, useState } from 'react'
import { applyCodeZoom, codeZoom, setCodeZoom, zoomForWheel } from '@/lib/codeZoom'

const SHOWN_MS = 1500

// CodeZoom resizes code when ⌘ or Ctrl is held while scrolling over a [data-zoom-area] (a transcript, a diff),
// as an editor zooms its code, and briefly shows the new size with a way back to 100%.
export function CodeZoom() {
  const zoom = codeZoom.use()
  const [shown, setShown] = useState(false)
  const [hovered, setHovered] = useState(false)
  const hide = useRef<ReturnType<typeof setTimeout>>(undefined)
  // Stored percents are whole, so tiny pinch steps accumulate here instead of rounding back to where they began.
  const live = useRef(zoom)

  useEffect(() => {
    if (Math.abs(live.current - zoom) >= 1) live.current = zoom
    applyCodeZoom(zoom)
  }, [zoom])

  useEffect(() => {
    const onWheel = (e: WheelEvent) => {
      if (!(e.ctrlKey || e.metaKey) || e.deltaY === 0) return
      if (!(e.target instanceof Element) || !e.target.closest('[data-zoom-area]')) return
      e.preventDefault()
      live.current = zoomForWheel(live.current, e.deltaY, e.deltaMode)
      setCodeZoom(live.current)
      setShown(true)
      clearTimeout(hide.current)
      hide.current = setTimeout(() => setShown(false), SHOWN_MS)
    }
    window.addEventListener('wheel', onWheel, { passive: false })
    return () => {
      window.removeEventListener('wheel', onWheel)
      clearTimeout(hide.current)
    }
  }, [])

  if (!shown && !hovered) return null
  return (
    <CodeZoomBadge
      zoom={zoom}
      onReset={() => {
        live.current = codeZoom.fallback
        setCodeZoom(codeZoom.fallback)
      }}
      onHover={setHovered}
    />
  )
}

export function CodeZoomBadge({ zoom, onReset, onHover }: { zoom: number; onReset: () => void; onHover?: (on: boolean) => void }) {
  return (
    <div
      role="status"
      onPointerEnter={() => onHover?.(true)}
      onPointerLeave={() => onHover?.(false)}
      className="fixed bottom-6 left-1/2 z-50 flex -translate-x-1/2 items-center gap-1 rounded-full border border-border-hairline bg-surface-panel py-1 pl-3 pr-1 text-text-body shadow-lg"
    >
      <span className="type-ui tabular-nums text-text-strong">Code {zoom}%</span>
      <button
        type="button"
        onClick={onReset}
        disabled={zoom === codeZoom.fallback}
        className="rounded-full px-2 py-0.5 type-ui font-semibold text-primary hover:bg-surface-hover disabled:text-text-faint disabled:hover:bg-transparent"
      >
        Reset
      </button>
    </div>
  )
}
