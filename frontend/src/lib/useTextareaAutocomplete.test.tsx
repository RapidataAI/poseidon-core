import { useRef, useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { useTextareaAutocomplete } from './useTextareaAutocomplete'

interface Item {
  id: string
  insert: string
}

const ITEMS: Item[] = [
  { id: 'alpha', insert: 'ALPHA' },
  { id: 'beta', insert: 'BETA' },
]

function Harness({
  initial = '',
  enabled = true,
  suppressAfterSelect,
}: {
  initial?: string
  enabled?: boolean
  suppressAfterSelect?: (item: Item) => string | null
}) {
  const ref = useRef<HTMLTextAreaElement>(null)
  const [value, setValue] = useState(initial)
  const { onKeyDown, overlay } = useTextareaAutocomplete(ref, value, setValue, {
    trigger: /(?:^|\s):([a-z]*)$/i,
    enabled,
    search: (q) => ITEMS.filter((i) => i.id.startsWith(q)),
    replacement: (i) => i.insert,
    suppressAfterSelect,
    keyOf: (i) => i.id,
    widthClassName: 'w-64',
    itemClassName: (a) => (a ? 'active' : ''),
    renderItem: (i) => <span>{i.id}</span>,
  })
  return (
    <div>
      <textarea
        ref={ref}
        aria-label="composer"
        value={value}
        onChange={(e) => setValue(e.target.value)}
        onKeyDown={(e) => {
          onKeyDown(e)
        }}
      />
      {overlay}
    </div>
  )
}

function typeInto(el: HTMLTextAreaElement, next: string) {
  fireEvent.change(el, { target: { value: next, selectionStart: next.length, selectionEnd: next.length } })
  el.setSelectionRange(next.length, next.length)
  fireEvent.keyUp(el)
}

describe('useTextareaAutocomplete', () => {
  it('opens on trigger, wraps arrows, and inserts on Enter/Tab', () => {
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback) => {
      cb(0)
      return 0
    })
    Element.prototype.scrollIntoView = vi.fn()

    render(<Harness />)
    const ta = screen.getByLabelText<HTMLTextAreaElement>('composer')

    typeInto(ta, ':')
    expect(screen.getByRole('button', { name: 'alpha' })).toHaveClass('active')
    expect(screen.getByRole('button', { name: 'beta' })).not.toHaveClass('active')

    // ArrowUp wraps to the last item; ArrowDown wraps back to the first; ArrowDown moves to beta.
    fireEvent.keyDown(ta, { key: 'ArrowUp' })
    expect(screen.getByRole('button', { name: 'beta' })).toHaveClass('active')
    fireEvent.keyDown(ta, { key: 'ArrowDown' })
    expect(screen.getByRole('button', { name: 'alpha' })).toHaveClass('active')
    fireEvent.keyDown(ta, { key: 'ArrowDown' })
    expect(screen.getByRole('button', { name: 'beta' })).toHaveClass('active')

    fireEvent.keyDown(ta, { key: 'Tab' })
    expect(ta.value).toBe('BETA')
    expect(ta.selectionStart).toBe(4)
    expect(screen.queryByRole('button', { name: 'alpha' })).toBeNull()
    vi.unstubAllGlobals()
  })

  it('reopens after Escape when the trigger is deleted and retyped', () => {
    Element.prototype.scrollIntoView = vi.fn()
    render(<Harness />)
    const ta = screen.getByLabelText<HTMLTextAreaElement>('composer')

    typeInto(ta, ':')
    expect(screen.getByRole('button', { name: 'alpha' })).toBeInTheDocument()

    // Escape closes the popover and suppresses the current ":" query across keyup.
    fireEvent.keyDown(ta, { key: 'Escape' })
    fireEvent.keyUp(ta, { key: 'Escape' })
    expect(screen.queryByRole('button', { name: 'alpha' })).toBeNull()

    // Deleting the trigger clears suppression so retyping ":" opens the menu again.
    typeInto(ta, '')
    typeInto(ta, ':')
    expect(screen.getByRole('button', { name: 'alpha' })).toBeInTheDocument()
  })

  it('suppresses reopening after select when suppressAfterSelect returns the completed query', () => {
    Element.prototype.scrollIntoView = vi.fn()
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback) => {
      cb(0)
      return 0
    })
    render(<Harness suppressAfterSelect={(item) => item.id} />)
    const ta = screen.getByLabelText<HTMLTextAreaElement>('composer')

    typeInto(ta, ':al')
    expect(screen.getByRole('button', { name: 'alpha' })).toBeInTheDocument()
    fireEvent.keyDown(ta, { key: 'Enter' })
    expect(ta.value).toBe('ALPHA')
    expect(screen.queryByRole('button', { name: 'alpha' })).toBeNull()
    vi.unstubAllGlobals()
  })

  it('ignores Enter during IME composition (isComposing or keyCode 229)', () => {
    Element.prototype.scrollIntoView = vi.fn()
    render(<Harness />)
    const ta = screen.getByLabelText<HTMLTextAreaElement>('composer')

    typeInto(ta, ':')
    expect(screen.getByRole('button', { name: 'alpha' })).toBeInTheDocument()

    act(() => {
      fireEvent.keyDown(ta, { key: 'Enter', keyCode: 229 })
    })
    expect(ta.value).toBe(':')
    expect(screen.getByRole('button', { name: 'alpha' })).toBeInTheDocument()
  })
})
