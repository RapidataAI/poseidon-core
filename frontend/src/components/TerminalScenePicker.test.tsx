import { afterEach, describe, expect, it } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { CLASSIC_TERMINAL, terminalScenePref } from '@/components/chat/terminalScenes'
import { TerminalSceneSettings } from './TerminalScenePicker'

afterEach(() => terminalScenePref.set(CLASSIC_TERMINAL))

describe('TerminalSceneSettings', () => {
  it('keeps the classic terminal until a scene is picked, and remembers the pick on this device', () => {
    render(<TerminalSceneSettings />)
    expect(screen.getByRole('button', { name: /Classic/ })).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(screen.getByRole('button', { name: /Night/ }))
    expect(screen.getByRole('button', { name: /Night/ })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: /Classic/ })).toHaveAttribute('aria-pressed', 'false')
    expect(localStorage.getItem('poseidon.terminalScene')).toBe('night')
  })
})
