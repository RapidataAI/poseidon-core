import { afterEach, describe, expect, it, vi } from 'vitest'
import '@/modules/install'
import { gatewayModules, runtimeConfigScript } from '../../mock/runtimeConfig'
import { readRuntimeConfig } from '@/lib/runtimeConfig'
import { MODULES, disabledModules, enabledModules } from '@/modules/registry'

const compiled = MODULES.map((m) => m.id)

function load(search: string, placeholder: boolean) {
  window.history.replaceState({}, '', `/sketches${search}`)
  document.getElementById('poseidon-runtime-config')?.remove()
  if (placeholder) {
    const el = document.createElement('script')
    el.id = 'poseidon-runtime-config'
    el.type = 'application/json'
    el.textContent = '__POSEIDON_RUNTIME_CONFIG__'
    document.body.appendChild(el)
  }
  new Function(runtimeConfigScript(compiled))()
}

afterEach(() => document.getElementById('poseidon-runtime-config')?.remove())

describe('the dev server\'s runtime config', () => {
  it('fills the dev page\'s runtime config placeholder', () => {
    load('?modules=dump,memory', true)
    expect(readRuntimeConfig().modules).toEqual(['dump', 'memory'])
    expect(enabledModules().map((m) => m.id)).toEqual(['dump', 'memory'])
    expect(disabledModules().map((m) => m.id)).toContain('splits')
  })

  it('adds the config to a page without one (Storybook), and switches every module off when empty', () => {
    load('?id=pages--inbox&modules=', false)
    expect(readRuntimeConfig().modules).toEqual([])
  })

  it('lists every compiled-in module without the parameter', () => {
    load('', true)
    expect(readRuntimeConfig().modules).toEqual(compiled)
    expect(enabledModules()).toEqual(MODULES)
    load('?id=pages--inbox', false)
    expect(readRuntimeConfig().modules).toEqual(compiled)
  })
})

describe('the dev server\'s list from a local gateway', () => {
  it('lists the modules the gateway runs, asking with the page\'s cookie', async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () =>
      Response.json([
        { id: 'scratch', enabled: true, status: 'ok' },
        { id: 'tasks', enabled: false, status: 'disabled' },
        { id: 'alpha', enabled: true, status: 'failed' },
      ]),
    )
    vi.stubGlobal('fetch', fetch)
    expect(await gatewayModules('http://localhost:8080', 'poseidon_session=s')).toEqual(['scratch', 'alpha'])
    const [url, init] = fetch.mock.calls[0]
    expect(String(url)).toBe('http://localhost:8080/api/modules')
    expect(init?.headers).toEqual({ cookie: 'poseidon_session=s' })
  })

  it('has no list while the gateway does not answer', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('', { status: 401 })))
    expect(await gatewayModules('http://localhost:8080')).toBeUndefined()
    vi.stubGlobal('fetch', vi.fn(async () => Promise.reject(new TypeError('fetch failed'))))
    expect(await gatewayModules('http://localhost:8080')).toBeUndefined()
  })
})
