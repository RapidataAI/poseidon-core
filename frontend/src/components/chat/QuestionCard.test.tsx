import { describe, expect, it } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import type { PendingQuestion, Session } from '@/api/types'
import { renderWithProviders } from '@/test/utils'
import { stubFetch } from '@/test/fetch'
import { QuestionCard } from './QuestionCard'

const session: Session = { name: 'v', phase: 'Running', ready: true, mode: 'cli', createdAt: new Date().toISOString() }
const question: PendingQuestion = {
  id: 'q1',
  questions: [{ question: 'What should happen to the PR?', options: [{ label: 'Close it' }, { label: 'Keep it' }] }],
}

describe('QuestionCard', () => {
  it('takes the message cursor on its answers: Enter types "Something else", ⌘⏎ sends', async () => {
    const calls = stubFetch()
    const { container } = renderWithProviders(
      <div data-keyscope="messages">
        <QuestionCard session={session} chat={{ id: 'c1', sessionKey: 'pane-1' }} question={question} />
      </div>,
    )
    const stops = [...container.querySelectorAll<HTMLElement>('[data-cursor]')]
    expect(stops.map((s) => s.dataset.cursor)).toEqual(['option', 'option', 'other'])

    stops[2].focus()
    fireEvent.keyDown(stops[2], { key: 'Enter' })
    expect(document.activeElement).toBe(screen.getByPlaceholderText('Something else…'))

    stops[0].focus()
    fireEvent.keyDown(stops[0], { key: 'Enter', code: 'Enter', metaKey: true })
    expect(calls).toHaveLength(0)
    fireEvent.click(stops[0])
    fireEvent.keyDown(stops[0], { key: 'Enter', code: 'Enter', metaKey: true })
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]).toMatchObject({
      url: '/api/sessions/v/answer',
      method: 'POST',
      body: { questionId: 'q1', chatId: 'c1', responses: [{ selected: ['Close it'] }] },
    })
  })

  it('keeps a half-written answer across a reload, and forgets it once sent', async () => {
    stubFetch()
    const card = () => <QuestionCard session={session} chat={{ id: 'c9' }} question={question} />
    const first = renderWithProviders(card())
    fireEvent.click(screen.getByText('Keep it'))
    fireEvent.change(screen.getByPlaceholderText('Something else…'), { target: { value: 'line one\nline two' } })
    first.unmount()

    renderWithProviders(card())
    const field = screen.getByPlaceholderText('Something else…') as HTMLTextAreaElement
    expect(field.value).toBe('line one\nline two')
    expect(screen.getByText('Keep it').closest('button')?.className).toContain('border-primary')
    fireEvent.keyDown(field, { key: 'Enter' })
    await waitFor(() => expect(localStorage.getItem('poseidon.question.c9')).toBeNull())
  })

  it('shows previews one question at a time: hover flips the shown preview, Send only on the last tab', () => {
    stubFetch()
    const previewed: PendingQuestion = {
      id: 'q2',
      questions: [
        { header: 'Budget', question: 'Which budget?', options: [{ label: 'Keep (Recommended)', preview: 'keeps **6%**' }, { label: 'Raise', preview: 'goes to **12%**' }] },
        { header: 'Docs', question: 'Which docs?', options: [{ label: 'Handle only' }] },
      ],
    }
    renderWithProviders(<QuestionCard session={session} chat={{ id: 'c1' }} question={previewed} />)
    const shown = (text: string) => screen.getByText(text).closest('[aria-hidden]')?.getAttribute('aria-hidden')
    expect([shown('keeps'), shown('goes to')]).toEqual(['false', 'true'])
    expect(screen.getByText('Recommended')).toBeTruthy()
    fireEvent.mouseEnter(screen.getByText('Raise'))
    expect([shown('keeps'), shown('goes to')]).toEqual(['true', 'false'])
    expect(screen.queryByText('Which docs?')).toBeNull()
    expect(screen.queryByText('Send answer')).toBeNull()
    fireEvent.click(screen.getByText('Next'))
    expect(screen.getByText('Which docs?')).toBeTruthy()
    expect(screen.getByText('Send answer')).toBeTruthy()
  })
})
