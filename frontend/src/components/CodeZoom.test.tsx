import { afterEach, describe, expect, it } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { codeZoom, setCodeZoom } from '@/lib/codeZoom'
import { CodeZoom } from './CodeZoom'

afterEach(() => setCodeZoom(100))

function renderPage() {
  return render(
    <>
      <nav data-testid="rail">rail</nav>
      <main>
        <header data-testid="header">header</header>
        <div data-zoom-area>
          <p data-testid="page">page</p>
        </div>
      </main>
      <CodeZoom />
    </>,
  )
}

describe('CodeZoom', () => {
  it('grows code on ⌘/Ctrl+scroll up and remembers it on this device', () => {
    renderPage()
    const wheel = fireEvent.wheel(screen.getByTestId('page'), { deltaY: -100, ctrlKey: true })
    expect(wheel).toBe(false)
    expect(codeZoom.get()).toBe(111)
    expect(document.documentElement.style.getPropertyValue('--code-zoom')).toBe('1.11')
    expect(localStorage.getItem('poseidon.codeZoom')).toBe('111')
    expect(screen.getByRole('status')).toHaveTextContent('Code 111%')
  })

  it('shrinks it on scroll down with ⌘, and Reset brings back 100%', () => {
    renderPage()
    fireEvent.wheel(screen.getByTestId('page'), { deltaY: 100, metaKey: true })
    expect(codeZoom.get()).toBe(90)
    fireEvent.click(screen.getByRole('button', { name: 'Reset' }))
    expect(codeZoom.get()).toBe(100)
  })

  it('leaves plain scrolling, and scrolling outside a chat or diff, alone', () => {
    renderPage()
    expect(fireEvent.wheel(screen.getByTestId('page'), { deltaY: -100 })).toBe(true)
    expect(fireEvent.wheel(screen.getByTestId('rail'), { deltaY: -100, ctrlKey: true })).toBe(true)
    expect(fireEvent.wheel(screen.getByTestId('header'), { deltaY: -100, ctrlKey: true })).toBe(true)
    expect(codeZoom.get()).toBe(100)
  })

  it('adds up small trackpad pinch steps instead of rounding each away', () => {
    renderPage()
    for (let i = 0; i < 20; i++) fireEvent.wheel(screen.getByTestId('page'), { deltaY: -2, ctrlKey: true })
    expect(codeZoom.get()).toBe(104)
  })

  it('stops at its bounds', () => {
    renderPage()
    for (let i = 0; i < 40; i++) fireEvent.wheel(screen.getByTestId('page'), { deltaY: 100, ctrlKey: true })
    expect(codeZoom.get()).toBe(codeZoom.min)
  })
})
