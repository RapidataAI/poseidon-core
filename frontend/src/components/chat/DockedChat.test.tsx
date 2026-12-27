import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { ApiError } from '@/api/client'
import { ChatStarter } from './DockedChat'

function renderStarter(props: Partial<Parameters<typeof ChatStarter>[0]> = {}) {
  const onSend = vi.fn()
  render(
    <ChatStarter intro="Ask away" placeholder="e.g." inputLabel="Ask" credentialHint="Add a credential." pending={false} error={null} onSend={onSend} {...props} />,
  )
  return { onSend, box: screen.getByRole('textbox', { name: 'Ask' }) }
}

describe('ChatStarter', () => {
  it.each([
    { key: { key: 'Enter' }, sent: ['fix it'] },
    { key: { key: 'Enter', shiftKey: true }, sent: [] },
    { key: { key: 'Enter', keyCode: 229 }, sent: [] },
  ])('sends the trimmed text on $key', ({ key, sent }) => {
    const { onSend, box } = renderStarter()
    fireEvent.change(box, { target: { value: '  fix it  ' } })
    fireEvent.keyDown(box, key)
    expect(onSend.mock.calls.map((c) => c[0])).toEqual(sent)
  })

  it('locks the composer while the chat starts', () => {
    const { onSend, box } = renderStarter({ pending: true, initialText: 'fix it' })
    expect(box).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: 'Start chat' }))
    expect(onSend).not.toHaveBeenCalled()
    expect(screen.getByText('Starting your vessel…')).toBeInTheDocument()
  })

  it.each([
    { error: new ApiError(428, { error: 'missing_credentials' }, 'x'), shown: 'Add a credential.' },
    { error: new Error('boom'), shown: 'boom' },
  ])('says why the chat did not start: $shown', ({ error, shown }) => {
    renderStarter({ error })
    expect(screen.getByText(shown)).toBeInTheDocument()
  })
})
