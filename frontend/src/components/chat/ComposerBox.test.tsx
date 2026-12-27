import { useRef, useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { createEvent, fireEvent, render, screen } from '@testing-library/react'
import { ComposerBox, ComposerTextarea } from './ComposerBox'

function Harness({
  disabled,
  keys,
  onSubmit,
  onFiles,
  onLeave,
  onKeyDownExtra,
}: {
  disabled?: boolean
  keys?: boolean
  onSubmit: () => void
  onFiles: (files: File[]) => void
  onLeave?: () => void
  onKeyDownExtra?: (e: React.KeyboardEvent<HTMLTextAreaElement>) => boolean
}) {
  const ref = useRef<HTMLTextAreaElement>(null)
  const [value, setValue] = useState('hello')
  return (
    <ComposerBox onFiles={onFiles} disabled={disabled}>
      <ComposerTextarea
        textareaRef={ref}
        value={value}
        onChange={setValue}
        onFiles={onFiles}
        onSubmit={onSubmit}
        disabled={disabled}
        rows={2}
        placeholder="Type here"
        keys={keys}
        onLeave={onLeave}
        onKeyDownExtra={onKeyDownExtra}
      />
    </ComposerBox>
  )
}

function pngFile(name = 'shot.png') {
  return new File(['x'], name, { type: 'image/png' })
}

describe('ComposerBox and ComposerTextarea', () => {
  it.each([
    { name: 'plain Enter submits', event: { key: 'Enter' }, wantSubmit: 1 },
    { name: 'Shift+Enter inserts newline without submitting', event: { key: 'Enter', shiftKey: true }, wantSubmit: 0 },
    { name: 'Enter during IME (keyCode 229) does not submit', event: { key: 'Enter', keyCode: 229 }, wantSubmit: 0 },
  ])('$name', ({ event, wantSubmit }) => {
    const onSubmit = vi.fn()
    render(<Harness onSubmit={onSubmit} onFiles={vi.fn()} />)
    fireEvent.keyDown(screen.getByPlaceholderText('Type here'), event)
    expect(onSubmit).toHaveBeenCalledTimes(wantSubmit)
  })

  it('lets onKeyDownExtra consume Enter before submit', () => {
    const onSubmit = vi.fn()
    render(<Harness onSubmit={onSubmit} onFiles={vi.fn()} onKeyDownExtra={() => true} />)
    fireEvent.keyDown(screen.getByPlaceholderText('Type here'), { key: 'Enter' })
    expect(onSubmit).not.toHaveBeenCalled()
  })

  it.each([
    { name: 'drop forwards files when enabled', disabled: false, wantCalls: 1 },
    { name: 'disabled swallows drop with preventDefault and skips onFiles', disabled: true, wantCalls: 0 },
  ])('$name', ({ disabled, wantCalls }) => {
    const onFiles = vi.fn()
    const { container } = render(<Harness disabled={disabled} onSubmit={vi.fn()} onFiles={onFiles} />)
    const box = container.firstElementChild!
    const file = pngFile()
    const drop = createEvent.drop(box, { dataTransfer: { files: [file], types: ['Files'] } })
    fireEvent(box, drop)
    expect(drop.defaultPrevented).toBe(true)
    expect(onFiles).toHaveBeenCalledTimes(wantCalls)
  })

  it('forwards pasted image files when enabled and ignores paste when disabled', () => {
    const onFiles = vi.fn()
    const { rerender } = render(<Harness onSubmit={vi.fn()} onFiles={onFiles} />)
    const ta = screen.getByPlaceholderText('Type here')
    const file = pngFile()
    fireEvent.paste(ta, { clipboardData: { items: [{ kind: 'file', type: 'image/png', getAsFile: () => file }] } })
    expect(onFiles).toHaveBeenCalledTimes(1)

    rerender(<Harness disabled onSubmit={vi.fn()} onFiles={onFiles} />)
    fireEvent.paste(ta, { clipboardData: { items: [{ kind: 'file', type: 'image/png', getAsFile: () => file }] } })
    expect(onFiles).toHaveBeenCalledTimes(1)
  })

  it.each([
    { name: 'keys={false} leaves composer.focus unbound', keys: false, disabled: false },
    { name: 'disabled falls through composer.focus without focusing', keys: true, disabled: true },
  ])('$name', ({ keys, disabled }) => {
    render(<Harness keys={keys} disabled={disabled} onSubmit={vi.fn()} onFiles={vi.fn()} />)
    const ta = screen.getByPlaceholderText('Type here')
    fireEvent.keyDown(window, { key: 'i' })
    expect(document.activeElement).not.toBe(ta)
  })

  it('focuses on i and blurs + calls onLeave on Escape when keys are enabled', () => {
    const onLeave = vi.fn()
    render(<Harness keys onLeave={onLeave} onSubmit={vi.fn()} onFiles={vi.fn()} />)
    const ta = screen.getByPlaceholderText('Type here')
    fireEvent.keyDown(window, { key: 'i' })
    expect(document.activeElement).toBe(ta)
    fireEvent.keyDown(ta, { key: 'Escape' })
    expect(document.activeElement).not.toBe(ta)
    expect(onLeave).toHaveBeenCalledOnce()
  })
})
