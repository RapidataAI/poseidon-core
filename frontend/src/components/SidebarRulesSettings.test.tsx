import { describe, expect, it } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
import { SidebarRulesSettings } from './SidebarRulesSettings'

const rules = { src: '', platform: 'section needs-you "Needs you"', org: '', warnings: [], stack: [] }

describe('SidebarRulesSettings', () => {
  it('checks a draft as it is typed, previews it, and saves only on Save', async () => {
    const calls = stubFetchRoutes([
      {
        match: (url, init) => url.startsWith('/api/sidebar/rules?dry=1') && init?.method === 'PUT',
        respond: () => ({
          ...rules,
          warnings: ['yours: line 2: unknown facts [nope]'],
          preview: { tab: 'all', tabs: [{ id: 'all', title: 'All', count: 3, asks: 0 }], sections: [{ id: 'open', title: 'Open', total: 3, page: 50, groups: [{ chats: [] }] }], nested: [], warnings: [] },
        }),
      },
      { match: '/api/sidebar/rules', body: rules },
    ])
    renderWithProviders(<SidebarRulesSettings />)
    fireEvent.change(await screen.findByRole('textbox', { name: 'Your sidebar rules' }), { target: { value: 'section x "X"\n  when nope' } })
    expect(await screen.findByText('yours: line 2: unknown facts [nope]')).toBeInTheDocument()
    expect(screen.getByLabelText('Preview')).toHaveTextContent('All 3')
    expect(calls.some((c) => c.url === '/api/sidebar/rules' && c.method === 'PUT')).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.find((c) => c.url === '/api/sidebar/rules' && c.method === 'PUT')?.body).toEqual({ src: 'section x "X"\n  when nope' }))
  })
})
