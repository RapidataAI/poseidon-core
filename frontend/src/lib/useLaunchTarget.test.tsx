import type { ReactNode } from 'react'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Contributor } from '@/modules/types'
import { useLaunchTarget } from '@/lib/useLaunchTarget'
import { ls } from '@/lib/storage'
import { stubFetch } from '@/test/fetch'
import { setRuntimeConfig, testQueryClient } from '@/test/utils'

const agents = vi.hoisted(() => {
  const harness = (id: string, order: number): Contributor => ({
    id,
    agents: { harnesses: [{ id: `${id}-cli`, label: id, order, defaultModel: `${id}/one`, tint: 'red', Glyph: () => null }] },
  })
  const base = harness('base', 0)
  const acme = harness('acme', 5)
  return { base, acme, on: [base, acme] }
})
vi.mock('@/modules/slots', async (load) => ({ ...(await load<typeof import('@/modules/slots')>()), contributors: () => agents.on }))

afterEach(() => {
  localStorage.clear()
  agents.on = [agents.base, agents.acme]
})

function mount() {
  const client = testQueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  return renderHook(() => useLaunchTarget({ persist: true }), { wrapper })
}

describe('useLaunchTarget effort', () => {
  it.each([
    { name: 'a pick stays with its chat', pin: false, next: '' },
    { name: 'a pin carries to the next chat', pin: true, next: 'ultracode' },
  ])('$name', ({ pin, next }) => {
    stubFetch([])
    ls.set('effort', 'max')
    const first = mount()
    expect(first.result.current.effort).toBe('')

    act(() => first.result.current.selectEffort('ultracode'))
    if (pin) act(() => first.result.current.pin())
    expect(first.result.current.effort).toBe('ultracode')

    expect(mount().result.current.effort).toBe(next)
  })
})

describe('useLaunchTarget harness', () => {
  it.each([
    { name: 'the first harness without a gateway default', baseOn: true, defaultHarness: undefined, stored: '', want: 'base-cli' },
    { name: "the gateway's default", baseOn: true, defaultHarness: 'acme-cli', stored: '', want: 'acme-cli' },
    { name: 'a stored preference over the default', baseOn: true, defaultHarness: 'acme-cli', stored: 'base-cli', want: 'base-cli' },
    { name: 'another harness when the stored one is off', baseOn: false, defaultHarness: undefined, stored: 'base-cli', want: 'acme-cli' },
    { name: 'a default only the gateway serves', baseOn: false, defaultHarness: 'srv-cli', stored: '', served: ['srv-cli'], want: 'srv-cli' },
    { name: 'no served default the gateway lacks', baseOn: false, defaultHarness: 'srv-cli', stored: '', served: [], want: 'acme-cli' },
  ])('opens on $name', ({ baseOn, defaultHarness, stored, served, want }) => {
    stubFetch([])
    agents.on = baseOn ? [agents.base, agents.acme] : [agents.acme]
    setRuntimeConfig({ defaultHarness, harnesses: served?.map((id) => ({ id })) })
    if (stored) ls.set('harness', stored)
    expect(mount().result.current.harness).toBe(want)
  })
})
