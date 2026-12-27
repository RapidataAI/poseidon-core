import { useRef, useState } from 'react'

export type SwipeEnd = 'left' | 'farLeft' | 'right'

// Past STEP the swipe acts; past FAR of the row's width a left swipe does its far action instead.
export const SWIPE_STEP = 72
export const SWIPE_FAR = 0.6

// useSwipe tracks a horizontal finger drag on a row. Mouse and pen never swipe: they have hover
// actions. The row needs touch-action: pan-y, or the browser keeps the drag for scrolling.
export function useSwipe(onEnd: (end: SwipeEnd) => void, enabled = true) {
  const [drag, setDrag] = useState({ dx: 0, width: 0 })
  const start = useRef<{ x: number; y: number; width: number; horizontal?: boolean } | null>(null)
  // A swipe ends in a click on the row under the finger; this swallows it.
  const swallowClick = useRef(false)

  const reset = () => {
    start.current = null
    setDrag({ dx: 0, width: 0 })
  }

  const end = ({ dx, width }: { dx: number; width: number }): SwipeEnd | undefined => {
    if (dx > SWIPE_STEP) return 'right'
    if (dx < -width * SWIPE_FAR) return 'farLeft'
    if (dx < -SWIPE_STEP) return 'left'
  }

  const handlers = enabled
    ? {
        onPointerDown: (e: React.PointerEvent<HTMLElement>) => {
          if (e.pointerType !== 'touch') return
          start.current = { x: e.clientX, y: e.clientY, width: e.currentTarget.offsetWidth }
        },
        onPointerMove: (e: React.PointerEvent<HTMLElement>) => {
          const s = start.current
          if (!s) return
          const x = e.clientX - s.x
          if (s.horizontal === undefined) {
            if (Math.abs(x) < 10 && Math.abs(e.clientY - s.y) < 10) return
            s.horizontal = Math.abs(x) > Math.abs(e.clientY - s.y)
            if (!s.horizontal) {
              start.current = null
              return
            }
            e.currentTarget.setPointerCapture?.(e.pointerId)
          }
          setDrag({ dx: x, width: s.width })
        },
        onPointerUp: () => {
          const s = start.current
          if (!s?.horizontal) {
            start.current = null
            return
          }
          swallowClick.current = true
          setTimeout(() => (swallowClick.current = false))
          const done = end(drag)
          reset()
          if (done) onEnd(done)
        },
        onPointerCancel: reset,
        onClickCapture: (e: React.MouseEvent) => {
          if (!swallowClick.current) return
          e.preventDefault()
          e.stopPropagation()
        },
      }
    : {}

  return { dx: drag.dx, end: drag.dx ? end(drag) : undefined, handlers }
}
