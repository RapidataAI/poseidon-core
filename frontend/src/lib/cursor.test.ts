import { afterEach, describe, expect, it } from 'vitest'
import { cursorAt, moveCursor, putCursor, cursorStops } from './cursor'

function transcript(n: number): HTMLElement {
  const scroller = document.createElement('div')
  for (let i = 0; i < n; i++) {
    const stop = document.createElement('div')
    stop.dataset.cursor = 'message'
    stop.dataset.seq = String(i)
    stop.tabIndex = -1
    scroller.append(stop)
  }
  document.body.append(scroller)
  return scroller
}

afterEach(() => {
  document.body.innerHTML = ''
})

describe('message cursor', () => {
  it('starts on the latest message, then steps up and down without falling off either end', () => {
    const el = transcript(3)
    const seq = () => cursorAt(el)?.dataset.seq
    expect(seq()).toBeUndefined()
    moveCursor(el, -1)
    expect(seq()).toBe('2')
    moveCursor(el, -1)
    moveCursor(el, -1)
    moveCursor(el, -1)
    expect(seq()).toBe('0')
    moveCursor(el, 1)
    expect(seq()).toBe('1')
  })

  it('ignores focus outside its transcript', () => {
    const el = transcript(2)
    const other = transcript(1)
    putCursor(other, cursorStops(other)[0])
    expect(cursorAt(el)).toBeNull()
  })
})
