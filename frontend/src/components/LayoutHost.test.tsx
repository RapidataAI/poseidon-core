import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { renderWithProviders } from '@/test/utils'
import { setLayout } from '@/lib/layout'
import { LS_PREFIX } from '@/lib/storage'
import { applyTheme } from '@/lib/theme'
import { LayoutHost } from './LayoutHost'
import { LayoutPicker } from './LayoutPicker'
import { SlotBoundary } from '@/modules/SlotBoundary'

let crashOverlay = false

vi.mock('@/layouts/tide/TideLayout', async () => {
  const { createElement } = await import('react')
  return { TideLayout: () => createElement('div', null, 'tide frame') }
})

vi.mock('@/modules/slots', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/modules/slots')>()
  const { createElement } = await import('react')
  const { Outlet: Page } = await import('react-router-dom')
  const kiosk = {
    id: 'kiosk',
    ShellOverlay: () => createElement('div', { role: 'status' }, 'confetti'),
    themes: [{ id: 'lounge', label: 'Lounge', swatch: '#000', scheme: 'dark' as const, layout: 'lounge' }],
    layouts: [
      {
        id: 'kiosk',
        label: 'Kiosk',
        description: 'The page alone.',
        Component: () => createElement('section', { 'aria-label': 'kiosk' }, createElement(Page)),
        default: true,
      },
      {
        id: 'lounge',
        label: 'Lounge',
        description: 'The page on a sofa.',
        Component: () => createElement('section', { 'aria-label': 'lounge' }, createElement(Page)),
      },
    ],
  }
  const broken = {
    id: 'broken-overlay',
    ShellOverlay: () => {
      if (crashOverlay) throw new Error('overlay boom')
      return null
    },
  }
  const withKiosk = () => [broken, kiosk, ...actual.contributors()]
  return {
    ...actual,
    shellSlot: (name: Parameters<typeof actual.shellSlot>[0]) => actual.shellSlot(name, withKiosk()),
    layoutContributions: () => actual.layoutContributions(withKiosk()),
    themeContributions: () => actual.themeContributions(withKiosk()),
  }
})

// Back to "never picked": the default is the modules' again.
afterEach(() => {
  crashOverlay = false
  applyTheme('tide-light')
  localStorage.clear()
  act(() => {
    window.dispatchEvent(new StorageEvent('storage', { key: LS_PREFIX + 'layout', newValue: null }))
  })
})

function renderHost() {
  renderWithProviders(
    <MemoryRouter>
      <Routes>
        <Route element={<LayoutHost />}>
          <Route index element={<p>inbox page</p>} />
        </Route>
      </Routes>
    </MemoryRouter>,
  )
}

function overlays() {
  return screen.getAllByRole('status').filter((el) => el.textContent === 'confetti')
}

describe('LayoutHost', () => {
  it('renders the layout a module makes the default until one is chosen, with each overlay once', () => {
    renderHost()
    expect(screen.getByRole('region', { name: 'kiosk' })).toHaveTextContent('inbox page')
    expect(overlays()).toHaveLength(1)
  })

  it("renders core's Tide once the reader picks it over the default", () => {
    act(() => setLayout('tide'))
    renderHost()
    expect(screen.getByText('tide frame')).toBeInTheDocument()
    expect(overlays()).toHaveLength(1)
  })

  it.each([
    ['one no enabled module offers', 'gone'],
    ['the retired classic layout', 'default'],
    ['a stored choice of a layout a theme brings', 'lounge'],
  ])('falls back to the default layout for %s', (_, stored) => {
    act(() => setLayout(stored))
    renderHost()
    expect(screen.getByRole('region', { name: 'kiosk' })).toBeInTheDocument()
  })

  it('renders the layout a theme brings over the chosen one, and back once the theme changes', () => {
    act(() => setLayout('tide'))
    act(() => applyTheme('lounge'))
    renderHost()
    expect(screen.getByRole('region', { name: 'lounge' })).toHaveTextContent('inbox page')
    act(() => applyTheme('tide-light'))
    expect(screen.getByText('tide frame')).toBeInTheDocument()
  })

  it('isolates a throwing ShellOverlay and recovers a SlotBoundary on resetKey change', () => {
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    crashOverlay = true
    renderHost()
    expect(screen.getByRole('region', { name: 'kiosk' })).toHaveTextContent('inbox page')
    expect(overlays()).toHaveLength(1)
    expect(errSpy).toHaveBeenCalledWith(
      '[poseidon] module "broken-overlay" (ShellOverlay) render failed',
      expect.any(Error),
      expect.any(String),
    )

    let shouldThrow = true
    const Flaky = () => {
      if (shouldThrow) throw new Error('slot boom')
      return <p>recovered</p>
    }
    const { rerender } = renderWithProviders(
      <SlotBoundary moduleId="flaky" slot="TestSlot" resetKey="a" fallback={<p>fallback</p>}>
        <Flaky />
      </SlotBoundary>,
    )
    expect(screen.getByText('fallback')).toBeInTheDocument()
    shouldThrow = false
    rerender(
      <SlotBoundary moduleId="flaky" slot="TestSlot" resetKey="b" fallback={<p>fallback</p>}>
        <Flaky />
      </SlotBoundary>,
    )
    expect(screen.getByText('recovered')).toBeInTheDocument()
    errSpy.mockRestore()
  })

  it('shows the no-access screen when the signed-in user holds role none', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      if (url.endsWith('/api/auth/user')) {
        return Promise.resolve(
          new Response(JSON.stringify({ sub: 'u1', email: 'outsider@example.com', name: 'Outsider', role: 'none' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          }),
        )
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    })
    try {
      renderHost()
      expect(await screen.findByRole('heading', { name: "You don't have access" })).toBeInTheDocument()
      expect(screen.getByText('outsider@example.com')).toBeInTheDocument()
      expect(screen.queryByRole('region', { name: 'kiosk' })).not.toBeInTheDocument()
    } finally {
      fetchSpy.mockRestore()
    }
  })
})

describe('LayoutPicker', () => {
  it("switches between core's layouts and a module's, offering no Classic", () => {
    renderWithProviders(<LayoutPicker />)
    const pick = (name: RegExp) => screen.getByRole('button', { name })
    expect(pick(/^Kiosk/)).toHaveAttribute('aria-pressed', 'true')
    expect(screen.queryByRole('button', { name: /^Classic/ })).not.toBeInTheDocument()
    fireEvent.click(pick(/^Minimal/))
    expect(pick(/^Minimal/)).toHaveAttribute('aria-pressed', 'true')
    expect(pick(/^Kiosk/)).toHaveAttribute('aria-pressed', 'false')
    expect(pick(/^Tide/)).toHaveAttribute('aria-pressed', 'false')
  })

  it("leaves out a theme's layout and keeps the reader's pick marked while that theme is on", () => {
    act(() => applyTheme('lounge'))
    renderWithProviders(<LayoutPicker />)
    expect(screen.queryByRole('button', { name: /^Lounge/ })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /^Kiosk/ })).toHaveAttribute('aria-pressed', 'true')
  })
})
