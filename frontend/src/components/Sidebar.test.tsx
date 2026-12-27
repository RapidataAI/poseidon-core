import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Sidebar } from './Sidebar'
import { renderWithProviders } from '@/test/utils'
import { useChrome } from '@/lib/chrome'
import { SIDEBAR_DEFAULT_WIDTH, SIDEBAR_MIN_WIDTH, resetSidebarWidth, sidebarMaxWidth } from '@/lib/sidebarWidth'

vi.mock('@/components/ChatList', () => ({ ChatList: () => <div /> }))

function renderSidebar() {
  return renderWithProviders(
    <MemoryRouter>
      <Sidebar />
    </MemoryRouter>,
  )
}

function drag(toClientX: number) {
  const sash = screen.getByRole('separator', { name: /resize chat sidebar/i })
  fireEvent.pointerDown(sash, { button: 0, pointerId: 1 })
  fireEvent.pointerMove(window, { clientX: toClientX })
  fireEvent.pointerUp(window)
}

// The rail starts at the viewport's left edge in jsdom (getBoundingClientRect is
// all zeroes), so a pointer at x is a rail of x pixels.
beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  resetSidebarWidth()
})

describe('Sidebar sash', () => {

  it('clamps a drag past the maximum, leaving the stage its floor', () => {
    renderSidebar()
    const max = sidebarMaxWidth()
    expect(max).toBeLessThan(window.innerWidth)
    drag(max + 400)
    expect(screen.getByRole('complementary')).toHaveStyle({ width: `${max}px` })
  })

  it('refits a too-wide rail when the window shrinks and restores it when it grows back', () => {
    const wide = window.innerWidth
    renderSidebar()
    const dragged = sidebarMaxWidth()
    drag(dragged)
    try {
      window.innerWidth = 900
      fireEvent(window, new Event('resize'))
      expect(screen.getByRole('complementary')).toHaveStyle({ width: `${sidebarMaxWidth(900)}px` })
    } finally {
      window.innerWidth = wide
      fireEvent(window, new Event('resize'))
    }
    expect(screen.getByRole('complementary')).toHaveStyle({ width: `${dragged}px` })
  })

  it('collapses the rail rather than shrinking past the minimum', () => {
    const seen: boolean[] = []
    function Probe() {
      seen.push(useChrome().sidebar)
      return null
    }
    renderWithProviders(
      <MemoryRouter>
        <Sidebar />
        <Probe />
      </MemoryRouter>,
    )
    drag(40)
    expect(seen.at(-1)).toBe(false)
  })

  it('grows an undragged rail with the window, and a double-click goes back to that', () => {
    const wide = window.innerWidth
    renderSidebar()
    try {
      window.innerWidth = 2560
      fireEvent(window, new Event('resize'))
      expect(screen.getByRole('complementary')).toHaveStyle({ width: '402px' })
      drag(SIDEBAR_MIN_WIDTH + 100)
      fireEvent(window, new Event('resize'))
      expect(screen.getByRole('complementary')).toHaveStyle({ width: `${SIDEBAR_MIN_WIDTH + 100}px` })
      fireEvent.doubleClick(screen.getByRole('separator', { name: /resize chat sidebar/i }))
      expect(screen.getByRole('complementary')).toHaveStyle({ width: '402px' })
    } finally {
      window.innerWidth = wide
      fireEvent(window, new Event('resize'))
    }
  })

  it('resizes with the arrow keys', () => {
    renderSidebar()
    const sash = screen.getByRole('separator', { name: /resize chat sidebar/i })
    fireEvent.keyDown(sash, { key: 'ArrowRight' })
    expect(screen.getByRole('complementary')).toHaveStyle({
      width: `${SIDEBAR_DEFAULT_WIDTH + 16}px`,
    })
  })

  it('ignores a drag in another tab', () => {
    renderSidebar()
    localStorage.setItem('poseidon.sidebarWidth', '500')
    fireEvent(window, new StorageEvent('storage', { key: 'poseidon.sidebarWidth', newValue: '500' }))
    expect(screen.getByRole('complementary')).toHaveStyle({ width: `${SIDEBAR_DEFAULT_WIDTH}px` })
  })
})
