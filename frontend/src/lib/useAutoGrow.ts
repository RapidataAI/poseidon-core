import { useLayoutEffect, type RefObject } from 'react'

export function fitToText(el: HTMLTextAreaElement) {
  // A hidden pane measures 0, which would stick as the height once it shows.
  if (!el.offsetWidth) return
  el.style.height = 'auto'
  el.style.height = `${el.scrollHeight + el.offsetHeight - el.clientHeight}px`
}

/**
 * Grows a textarea to fit its text, whenever the value or the width changes.
 * The cap stays in CSS: give the element a `max-h-*` class.
 */
export function useAutoGrow(ref: RefObject<HTMLTextAreaElement | null>, value: unknown, rows?: number) {
  useLayoutEffect(() => {
    if (ref.current) fitToText(ref.current)
  }, [ref, value, rows])

  useLayoutEffect(() => {
    const el = ref.current
    if (!el || typeof ResizeObserver === 'undefined') return
    let width = el.offsetWidth
    let frame = 0
    // Resizing inside the callback raises a "ResizeObserver loop" window error, so wait for the next frame.
    const observer = new ResizeObserver(() => {
      if (el.offsetWidth === width) return
      width = el.offsetWidth
      cancelAnimationFrame(frame)
      frame = requestAnimationFrame(() => fitToText(el))
    })
    observer.observe(el)
    return () => {
      observer.disconnect()
      cancelAnimationFrame(frame)
    }
  }, [ref])
}
