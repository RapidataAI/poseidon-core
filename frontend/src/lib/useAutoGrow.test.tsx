import { useRef } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { useAutoGrow } from './useAutoGrow'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function Field() {
  const ref = useRef<HTMLTextAreaElement>(null)
  useAutoGrow(ref, 'text')
  return <textarea ref={ref} />
}

it('fits a field that mounted in a hidden pane once the pane shows', () => {
  let width = 0
  let resized = () => {}
  vi.stubGlobal('ResizeObserver', class { constructor(cb: () => void) { resized = cb } observe() {} disconnect() {} })
  vi.stubGlobal('requestAnimationFrame', (cb: () => void) => { cb(); return 1 })
  vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockImplementation(() => width)
  vi.spyOn(Element.prototype, 'scrollHeight', 'get').mockImplementation(() => (width ? 38 : 0))

  render(<Field />)
  const field = screen.getByRole('textbox')
  expect(field.style.height).toBe('')
  width = 600
  resized()
  expect(field.style.height).toBe('38px')
})
