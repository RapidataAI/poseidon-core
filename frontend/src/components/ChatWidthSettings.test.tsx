import { afterEach, describe, expect, it } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { wideChat } from '@/lib/chatWidth'
import { ChatWidthSettings } from './ChatWidthSettings'

afterEach(() => wideChat.set(false))

describe('ChatWidthSettings', () => {
  it('keeps the narrow column until switched, and remembers the switch on this device', () => {
    render(<ChatWidthSettings />)
    const toggle = screen.getByRole('switch', { name: 'Wide conversation' })
    expect(toggle).toHaveAttribute('aria-checked', 'false')
    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-checked', 'true')
    expect(wideChat.get()).toBe(true)
    expect(localStorage.getItem('poseidon.wideChat')).toBe('1')
  })
})
