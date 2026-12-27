import { afterEach, describe, expect, it } from 'vitest'
import '@/modules/install'
import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { qk as coreQk } from '@/api/hooks'
import type { Credentials, SharedCredentials } from '@/api/types'
import { modelSwitchedOff } from '@/lib/agentCatalog'
import { endpointGroups, openRouterGroups } from './models'
import { OpenRouterSlot } from './OpenRouterSlot'
import type { OpenRouterModel } from './types'

function switchOn(modules: string[]) {
  document.getElementById('poseidon-runtime-config')?.remove()
  const el = document.createElement('script')
  el.id = 'poseidon-runtime-config'
  el.type = 'application/json'
  el.textContent = JSON.stringify({ modules })
  document.body.appendChild(el)
}

afterEach(() => document.getElementById('poseidon-runtime-config')?.remove())

describe('the openrouter module', () => {
  it('marks a pick on its models as switched off only while it is off', () => {
    switchOn(['board', 'claude'])
    expect(modelSwitchedOff('openrouter/x-ai/grok-4.6')).toBe(true)
    expect(modelSwitchedOff('claude-opus-5')).toBe(false)
    switchOn(['board', 'openrouter', 'claude'])
    expect(modelSwitchedOff('openrouter/x-ai/grok-4.6')).toBe(false)
  })
})

describe('openRouterGroups', () => {
  const opus: OpenRouterModel = {
    id: 'anthropic/claude-opus-5',
    name: 'Anthropic: Claude Opus 5',
    contextLength: 200000,
    promptPrice: 5,
    completionPrice: 25,
    free: false,
  }
  const free: OpenRouterModel = { id: 'vendor/free', name: 'Vendor: Free', contextLength: 1_000_000, promptPrice: 0, completionPrice: 0, free: true }

  it('falls back to the pinned ids while the catalog is missing', () => {
    const [group] = openRouterGroups(undefined)
    expect(group.label).toBe('OpenRouter')
    expect(group.models[0]).toEqual({ value: 'openrouter/anthropic/claude-opus-5', label: 'anthropic/claude-opus-5', short: 'claude-opus-5' })
  })

  it('splits the catalog into the pinned flagships and the rest', () => {
    expect(openRouterGroups([free, opus])).toEqual([
      {
        provider: 'openrouter',
        label: 'OpenRouter · popular',
        models: [{ value: 'openrouter/anthropic/claude-opus-5', label: 'Anthropic: Claude Opus 5', short: 'claude-opus-5', blurb: '200K ctx · $5/M in' }],
      },
      {
        provider: 'openrouter',
        label: 'OpenRouter · all 1',
        models: [{ value: 'openrouter/vendor/free', label: 'Vendor: Free', short: 'free', blurb: '1M ctx · free' }],
      },
    ])
  })
})

describe('endpointGroups', () => {
  it('lists a deployment endpoint under its own prefix, and nothing without one', () => {
    expect(endpointGroups(undefined)).toEqual([])
    expect(endpointGroups([{ id: 'local', name: 'Local vLLM', models: [{ id: 'qwen3-coder', contextLength: 131072 }, { id: 'tiny', name: 'Tiny' }] }])).toEqual([
      {
        provider: 'local',
        label: 'Local vLLM',
        models: [
          { value: 'local/qwen3-coder', label: 'qwen3-coder', short: 'qwen3-coder', blurb: '131K ctx' },
          { value: 'local/tiny', label: 'Tiny', short: 'tiny', blurb: undefined },
        ],
      },
    ])
  })
})

describe('OpenRouterSlot', () => {
  it('reads core\'s personal and shared key state', () => {
    const qc = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    qc.setQueryData<Partial<Credentials>>(coreQk.credentials, { hasOpenRouter: false })
    qc.setQueryData<SharedCredentials>(coreQk.sharedCredentials, { hasOpenRouter: true, setBy: 'admin@example.com', canManage: false })
    render(
      <QueryClientProvider client={qc}>
        <OpenRouterSlot highlight={false} />
      </QueryClientProvider>,
    )
    expect(screen.getByText('shared key', { exact: false })).toBeInTheDocument()
    expect(screen.getByText(/Your sessions run on the shared team key/)).toBeInTheDocument()
    expect(screen.getByText('Installed by admin@example.com. Only an admin can change it.')).toBeInTheDocument()
  })
})
