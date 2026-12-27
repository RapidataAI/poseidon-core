import { afterEach, describe, expect, it } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { opensOnTerminal } from '@/lib/stage'
import { ChatOpensOnSettings } from './ChatOpensOnSettings'

afterEach(() => opensOnTerminal.set(false))

describe('ChatOpensOnSettings', () => {
  it('opens chats on the conversation until switched, and remembers the switch on this device', () => {
    render(<ChatOpensOnSettings />)
    const toggle = screen.getByRole('switch', { name: 'Open chats on the terminal' })
    expect(toggle).toHaveAttribute('aria-checked', 'false')
    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-checked', 'true')
    expect(opensOnTerminal.get()).toBe(true)
    expect(localStorage.getItem('poseidon.chatOpensOnTerminal')).toBe('1')
  })
})
