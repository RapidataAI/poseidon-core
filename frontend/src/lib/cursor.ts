// The message cursor is DOM focus on one stop (a message, or a "What I did") marked data-cursor
// inside the transcript scroller, so a focus ring shows it and Tab never lands on it.

const GAP = 12

export function cursorStops(scroller: HTMLElement): HTMLElement[] {
  return Array.from(scroller.querySelectorAll<HTMLElement>('[data-cursor]'))
}

// cursorAt is the stop that has focus, if any.
export function cursorAt(scroller: HTMLElement): HTMLElement | null {
  const el = document.activeElement
  const stop = el instanceof HTMLElement ? el.closest<HTMLElement>('[data-cursor]') : null
  return stop && scroller.contains(stop) ? stop : null
}

// reveal scrolls a stop into view: its top when it starts off screen or is taller than the view,
// otherwise just enough to show its bottom.
export function reveal(scroller: HTMLElement, stop: HTMLElement) {
  const view = scroller.getBoundingClientRect()
  const box = stop.getBoundingClientRect()
  const top = box.top - view.top
  if (top < GAP || top > view.height - 48) scroller.scrollTop += top - GAP
  else if (box.bottom > view.bottom && box.height < view.height - GAP) scroller.scrollTop += box.bottom - view.bottom + GAP
}

export function putCursor(scroller: HTMLElement, stop: HTMLElement | undefined): boolean {
  if (!stop) return false
  stop.focus({ preventScroll: true })
  reveal(scroller, stop)
  return true
}

// moveCursor steps the cursor by one stop, or puts it on the last stop on screen when it has none.
export function moveCursor(scroller: HTMLElement, by: 1 | -1): boolean {
  const stops = cursorStops(scroller)
  const at = cursorAt(scroller)
  if (!at) return putCursor(scroller, lastOnScreen(scroller))
  const next = stops[stops.indexOf(at) + by]
  return next ? putCursor(scroller, next) : true
}

// lastOnScreen is the last stop whose top shows in the scroller, else the latest one.
export function lastOnScreen(scroller: HTMLElement): HTMLElement | undefined {
  const stops = cursorStops(scroller)
  const view = scroller.getBoundingClientRect()
  const shown = stops.filter((s) => {
    const top = s.getBoundingClientRect().top
    return top >= view.top && top < view.bottom
  })
  return shown.at(-1) ?? stops.at(-1)
}
