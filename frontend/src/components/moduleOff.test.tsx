import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, within } from '@testing-library/react'
import { MemoryRouter, Routes } from 'react-router-dom'
import { stubFetch } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { navGroupAt } from '@/lib/navTabs'
import { moduleRoutes } from '@/modules/routes'
import { MobileTabBar } from './MobileTabBar'
import { NavRail } from '@/layouts/tide/NavRail'
import { TideSectionPane } from '@/layouts/tide/TideSectionPane'

// The nav's fixture modules, and the gateway's runtime config with beta switched off.
vi.mock('@/modules/registry', async () => (await import('@/test/navFixture')).fixtureRegistry())
vi.hoisted(() => {
  document.getElementById('poseidon-runtime-config')!.textContent = JSON.stringify({ modules: ['requests', 'nav-groups', 'scratch', 'other', 'alpha', 'sketches'] })
})

beforeEach(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  stubFetch()
})

function shell(path: string) {
  return renderWithProviders(
    <MemoryRouter initialEntries={[path]}>
      <NavRail />
      <TideSectionPane onPalette={() => {}} />
      <Routes>{moduleRoutes()}</Routes>
      <MobileTabBar />
    </MemoryRouter>,
  )
}

describe('a switched-off module\'s page', () => {
  it('keeps its group\'s other pages beside the rail and on the phone', () => {
    shell('/beta/b_1')
    expect(screen.getByText('This module is not enabled on this deployment.')).toBeInTheDocument()
    const strip = within(screen.getByRole('complementary', { name: 'Writing pages' }))
    expect(strip.getAllByRole('link').map((l) => l.textContent)).toEqual(['Alpha', 'Sketches', 'Scratch'])
    expect(strip.queryByRole('link', { current: 'page' })).not.toBeInTheDocument()
    const phone = within(screen.getByRole('navigation', { name: 'Writing pages' }))
    expect(phone.getAllByRole('link').map((l) => l.textContent)).toEqual(['Alpha', 'Sketches', 'Scratch'])
  })

  it('marks a group left with one page current only on that page', () => {
    const { unmount } = shell('/runs')
    expect(screen.getByText('This module is not enabled on this deployment.')).toBeInTheDocument()
    const rail = () => within(screen.getByRole('navigation', { name: 'Sections' }))
    let inbox = rail().getByRole('link', { name: /^Inbox/ })
    expect(inbox).toHaveAttribute('href', '/inbox')
    expect(inbox).not.toHaveAttribute('aria-current')
    unmount()

    shell('/inbox')
    inbox = rail().getByRole('link', { name: /^Inbox/ })
    expect(inbox).toHaveAttribute('aria-current', 'page')
  })

  it('belongs to no group when no module claims the route', () => {
    expect(navGroupAt('/beta')?.id).toBe('writing')
    expect(navGroupAt('/settings')).toBeUndefined()
    expect(navGroupAt('/beta', [])).toBeUndefined()
  })
})
