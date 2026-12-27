import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import type { ModuleSetting } from '@/api/types'
import { ModuleSettingsPage } from '@/components/ModuleSettingsPage'
import { renderWithProviders } from '@/test/utils'

afterEach(() => {
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const setting = (s: Partial<ModuleSetting>): ModuleSetting => ({ key: 'LIMIT', label: 'Limit', kind: 'int', default: '5', value: '5', source: 'default', ...s })
const saved = { value: '7', at: '2026-01-01T00:00:00Z' }

const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })
const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))

it.each([
  { name: 'an edit is saved as text', row: setting({}), act: () => type('Limit', '0'), body: { LIMIT: '0' } },
  { name: 'a saved value resets with null', row: setting({ value: '7', source: 'saved', saved }), act: () => click('Reset to default'), body: { LIMIT: null } },
  { name: 'an emptied list is saved empty', row: setting({ kind: 'list', default: 'a,b', value: 'a,b' }), act: () => type('Limit', ''), body: { LIMIT: '' } },
  { name: 'a switch saves true or false', row: setting({ kind: 'bool', default: 'true', value: 'true' }), act: () => fireEvent.click(screen.getByRole('switch')), body: { LIMIT: 'false' } },
  { name: 'a value can wait under one set in Helm', row: setting({ value: '9', source: 'helm' }), act: () => (click('Save a value for later'), type('Limit', '3')), body: { LIMIT: '3' } },
])('$name', async ({ row, act, body }) => {
  const puts: unknown[] = []
  vi.stubGlobal('fetch', vi.fn(async (_: RequestInfo | URL, init?: RequestInit) => {
    puts.push(JSON.parse(String(init?.body)))
    return json({ error: 'invalid_settings', message: 'nothing was saved', settings: { LIMIT: 'LIMIT is refused' } }, 400)
  }))
  renderWithProviders(<ModuleSettingsPage module={{ id: 'watch', title: 'Watch', settings: [row] }} />)
  await screen.findByText('Limit')
  expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
  act()
  click('Save')
  await waitFor(() => expect(puts).toEqual([body]))
  expect(await screen.findByText('LIMIT is refused')).toBeInTheDocument()
})
