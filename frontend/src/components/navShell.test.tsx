import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { placeSidebar } from '@/test/sidebar'
import { TideLayout } from '@/layouts/tide/TideLayout'
import { MobileTabBar } from './MobileTabBar'

// The nav's fixture modules, every one of them on.
vi.mock('@/modules/registry', async () => (await import('@/test/navFixture')).fixtureRegistry())

const now = new Date().toISOString()

beforeEach(() => {
  stubFetchRoutes({
    '/api/sidebar': placeSidebar([{ id: 'quota', title: 'Raise the quota cap', source: 'dashboard', vessel: 'session-quota', createdAt: now }], '/api/sidebar'),
    '/api/sessions': { items: [] },
    '/api/machines': [],
  })
})

function Page() {
  return <p data-testid="page">{useLocation().pathname}</p>
}

describe('the shell around a group of pages', () => {
  it("offers Chat, Inbox and each group's landing page on the phone", () => {
    const { container } = renderWithProviders(
      <MemoryRouter initialEntries={['/tasks']}>
        <MobileTabBar />
      </MemoryRouter>,
    )
    const bar = within(container.querySelector('nav:last-of-type') as HTMLElement)
    expect(bar.getAllByRole('link').map((l) => [l.textContent, l.getAttribute('href')])).toEqual([
      ['Chat', '/'],
      ['Inbox', '/inbox'],
      ['Sketches', '/sketches'],
      ['Tasks', '/tasks'],
    ])
    expect(screen.getByRole('navigation', { name: 'Plan pages' })).toBeInTheDocument()
  })

  it('reaches every other group through More on the phone, lit while on one of its pages', async () => {
    const { container } = renderWithProviders(
      <MemoryRouter initialEntries={['/timers']}>
        <MobileTabBar />
      </MemoryRouter>,
    )
    const more = within(container.querySelector('nav:last-of-type') as HTMLElement).getByRole('button', { name: 'More' })
    expect(more).toHaveClass('text-primary')
    await userEvent.click(more)
    const sheet = await screen.findByRole('dialog', { name: 'More' })
    expect(within(sheet).getAllByRole('region').map((r) => r.getAttribute('aria-label'))).toEqual(['Tools', 'Gamma'])
    expect(within(sheet).getAllByRole('link').map((l) => l.getAttribute('href'))).toEqual(['/deltas', '/timers', '/gamma'])
  })

  it("lists a group's pages beside it outside Chat in Tide, and the chats inside it", () => {
    const view = (path: string) =>
      renderWithProviders(
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route element={<TideLayout />}>
              <Route path="*" element={<Page />} />
            </Route>
          </Routes>
        </MemoryRouter>,
      )
    const inbox = view('/inbox')
    expect(screen.getByRole('complementary', { name: 'Inbox pages' })).toBeInTheDocument()
    expect(screen.queryByRole('tablist', { name: 'Whose chats' })).not.toBeInTheDocument()
    inbox.unmount()
    view('/')
    expect(screen.getByRole('tablist', { name: 'Whose chats' })).toBeInTheDocument()
    expect(screen.queryByRole('complementary', { name: 'Inbox pages' })).not.toBeInTheDocument()
  })
})
