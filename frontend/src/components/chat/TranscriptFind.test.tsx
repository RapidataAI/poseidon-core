import { describe, expect, it } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { useRef } from 'react'
import type { Message } from '@/api/types'
import { useTranscriptFind } from './TranscriptFind'

const messages: Message[] = ['raise the budget', 'tests pass', 'budget is 5k now', 'merged'].map((text, seq) => ({
  role: seq % 2 ? 'assistant' : 'user',
  text,
  seq,
}))

function Transcript() {
  const ref = useRef<HTMLDivElement>(null)
  const find = useTranscriptFind(ref, messages, true)
  return (
    <div>
      {find.bar}
      <div ref={ref} data-keyscope="messages">
        {messages.map((m) => (
          <div key={m.seq} data-cursor="message" data-seq={m.seq} tabIndex={-1}>
            {m.text}
          </div>
        ))}
      </div>
    </div>
  )
}

const cursor = () => (document.activeElement as HTMLElement | null)?.dataset.seq

describe('find in this chat', () => {
  it('finds from the cursor, jumps on Enter, and steps between matches on n and N', () => {
    render(<Transcript />)
    const rows = document.querySelectorAll<HTMLElement>('[data-cursor]')
    rows[3].focus()
    fireEvent.keyDown(rows[3], { key: '/' })
    const box = screen.getByRole('textbox', { name: 'Find in this chat' })
    fireEvent.change(box, { target: { value: 'budget' } })
    expect(screen.getByRole('search')).toHaveTextContent('2 of 2')
    fireEvent.keyDown(box, { key: 'Enter' })
    expect(cursor()).toBe('2')
    expect(screen.queryByRole('search')).not.toBeInTheDocument()
    fireEvent.keyDown(document.activeElement!, { key: 'N' })
    expect(cursor()).toBe('0')
    fireEvent.keyDown(document.activeElement!, { key: 'n' })
    expect(cursor()).toBe('2')
  })

  it('puts the cursor back where it was on Esc', () => {
    render(<Transcript />)
    const rows = document.querySelectorAll<HTMLElement>('[data-cursor]')
    rows[1].focus()
    fireEvent.keyDown(rows[1], { key: '/' })
    const box = screen.getByRole('textbox', { name: 'Find in this chat' })
    fireEvent.change(box, { target: { value: 'merged' } })
    fireEvent.keyDown(box, { key: 'Escape' })
    expect(cursor()).toBe('1')
  })
})
