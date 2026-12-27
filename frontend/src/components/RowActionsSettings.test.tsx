import { afterEach, describe, expect, it } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { slideRowActions } from '@/lib/sidebarPrefs'
import { RowActionsSettings } from './RowActionsSettings'

afterEach(() => slideRowActions.set(false))

describe('RowActionsSettings', () => {
  it('is off by default and switches on', () => {
    render(<RowActionsSettings />)
    const toggle = screen.getByRole('switch', { name: 'Slide chat actions out from the left' })
    expect(toggle).not.toBeChecked()
    fireEvent.click(toggle)
    expect(slideRowActions.get()).toBe(true)
  })
})
