import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { stubFetch } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { TideChatPane } from '@/layouts/tide/TideChatPane'
import { NavRail } from '@/layouts/tide/NavRail'

vi.mock('@/modules/slots', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/modules/slots')>()
  const { createElement } = await import('react')
  const sparkles = {
    id: 'sparkles',
    BrandBadge: () => createElement('span', null, 'badge'),
    AfterBrand: () => createElement('span', null, 'after brand'),
  }
  return {
    ...actual,
    shellSlot: (name: Parameters<typeof actual.shellSlot>[0]) =>
      actual.shellSlot(name, [...actual.contributors(), sparkles]),
  }
})

beforeEach(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  stubFetch()
})

describe('brand slots', () => {
  it("put a brand badge inside Tide's brand link and a module's after-brand atop its chat column", () => {
    renderWithProviders(
      <MemoryRouter>
        <NavRail />
        <TideChatPane onPalette={() => {}} />
      </MemoryRouter>,
    )
    expect(screen.getByRole('link', { name: 'Poseidon home' })).toContainElement(screen.getByText('badge'))
    expect(screen.getByText('after brand')).toBeInTheDocument()
  })
})
