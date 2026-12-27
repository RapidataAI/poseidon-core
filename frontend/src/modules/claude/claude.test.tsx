import { afterEach, expect, it, vi } from 'vitest'
import '@/modules/install'
import { screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { CredentialsPanel } from '@/components/CredentialsPanel'
import { agentCatalog, credentialSlotFor, modelProvider, modelSwitchedOff } from '@/lib/agentCatalog'
import { readRuntimeConfig } from '@/lib/runtimeConfig'
import { renderWithProviders, setRuntimeConfig } from '@/test/utils'
import claude from '.'
import { ClaudeSlot } from './ClaudeSlot'

afterEach(() => {
  vi.unstubAllGlobals()
})

function stubCredentials(creds: object) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const body = String(input).endsWith('/api/user/credentials') ? creds : {}
      return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }),
  )
}

it.each([
  { on: true, harnesses: ['claude'], providers: ['claude'], owner: 'claude', off: false, slot: 'claude' },
  { on: false, harnesses: [], providers: [], owner: undefined, off: true, slot: undefined },
])('serves Claude only while its module is on: $on', async ({ on, harnesses, providers, owner, off, slot }) => {
  const from = on ? [claude] : []
  setRuntimeConfig({ modules: (readRuntimeConfig().modules ?? []).filter((m) => on || m !== 'claude') })
  const c = agentCatalog(from)
  expect(c.harnesses.map((h) => h.id)).toEqual(harnesses)
  expect(c.providers.map((p) => p.id)).toEqual(providers)
  expect(modelProvider('claude-opus-5', from)?.id).toBe(owner)
  expect(modelSwitchedOff('claude-opus-5')).toBe(off)
  expect(credentialSlotFor({ status: 428, code: 'missing_credentials' }, from)).toBe(slot)

  stubCredentials({ hasClaude: false, hasOpenRouter: false })
  renderWithProviders(
    <MemoryRouter>
      <CredentialsPanel slots={c.credentials} />
    </MemoryRouter>,
  )
  expect(await screen.findByRole('tab', { name: /^Agents/ })).toBeInTheDocument()
  expect(screen.queryByText('Claude') !== null).toBe(on)
})

it.each([
  ['both windows', { fiveHour: { usedPercentage: 71.4 }, sevenDay: { usedPercentage: 32 } }, ['5h usage', 'Week usage'], ['71', '32']],
  ['weekly only', { sevenDay: { usedPercentage: 93 } }, ['Week usage'], ['93']],
  ['no report', undefined, [], []],
])('shows a Claude token its usage: %s', async (_, usage, bars, values) => {
  stubCredentials({
    hasClaude: true,
    hasOpenRouter: false,
    claudeTokens: [{ id: 'tok_a', label: 'Max plan', default: true, mode: 'oauth' }],
    claudeUsage: usage ? { tok_a: { ...usage, observedAt: new Date().toISOString() } } : undefined,
  })
  renderWithProviders(<ClaudeSlot highlight={false} />)
  expect(await screen.findByRole('button', { name: 'Rename Max plan' })).toBeInTheDocument()
  const got = screen.queryAllByRole('progressbar')
  expect(got.map((b) => b.getAttribute('aria-label'))).toEqual(bars)
  expect(got.map((b) => b.getAttribute('aria-valuenow'))).toEqual(values)
})
