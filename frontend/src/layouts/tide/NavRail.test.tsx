import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { NavRail } from './NavRail'

function stubApi() {
  stubFetchRoutes({ '/api/auth/user': { email: 'riley@example.com', name: 'Riley Quinn' } }, { items: [] })
}

describe('NavRail', () => {
  it('renders theme toggle, Settings, and Account links in full mode', async () => {
    stubApi()
    renderWithProviders(
      <MemoryRouter initialEntries={['/inbox']}>
        <NavRail />
      </MemoryRouter>,
    )
    expect(screen.getByRole('button', { name: /theme$/i })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Account' })).toBeInTheDocument()
  })

  it('omits theme toggle and Account link and labels icons in compact mode', async () => {
    stubApi()
    renderWithProviders(
      <MemoryRouter initialEntries={['/inbox']}>
        <NavRail compact />
      </MemoryRouter>,
    )
    expect(screen.queryByRole('button', { name: /theme$/i })).toBeNull()
    expect(screen.queryByRole('link', { name: 'Account' })).toBeNull()
    expect(screen.getByRole('link', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Inbox' })).toHaveAttribute('aria-current', 'page')
  })
})
