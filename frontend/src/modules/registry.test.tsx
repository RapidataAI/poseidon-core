import { describe, expect, it } from 'vitest'
import '@/modules/install'
import { render, screen } from '@testing-library/react'
import { MemoryRouter, Routes } from 'react-router-dom'
import { readRuntimeConfig } from '@/lib/runtimeConfig'
import { MODULES, disabledModules, enabledModules } from './registry'
import { moduleRoutes } from './routes'

describe('registry', () => {
  it('turns no module on without a list from the gateway', () => {
    const el = document.getElementById('poseidon-runtime-config')!
    const setup = el.textContent
    try {
      for (const config of ['__POSEIDON_RUNTIME_CONFIG__', JSON.stringify({ buildId: 'b1' })]) {
        el.textContent = config
        expect(enabledModules()).toEqual([])
        expect(disabledModules()).toEqual(MODULES)
      }
    } finally {
      el.textContent = setup
    }
  })

  it('reads the runtime config, which the test setup fills with every compiled-in module', () => {
    expect([...(readRuntimeConfig().modules ?? [])].sort()).toEqual(MODULES.map((m) => m.id).sort())
    expect(enabledModules()).toEqual(MODULES)
    expect(disabledModules()).toEqual([])
  })

  it('follows the list the gateway sends', () => {
    expect(enabledModules([])).toEqual([])
    expect(disabledModules([])).toEqual(MODULES)
    expect(enabledModules(['dump']).map((m) => m.id)).toEqual(['dump'])
  })

  it('keeps module ids unique and routes relative to the shell', () => {
    expect(new Set(MODULES.map((m) => m.id)).size).toBe(MODULES.length)
    for (const m of MODULES) {
      expect(m.id).toMatch(/^[a-z][a-z0-9]*(-[a-z0-9]+)*$/)
      for (const r of m.routes) expect(r.path.startsWith('/')).toBe(false)
    }
  })
})

const deepLinks = MODULES.flatMap((m) =>
  m.routes.map((r) => ({ title: m.title, url: '/' + r.path.replace(/:[^/]+/g, 'x').replace(/\*$/, 'x') })),
)

describe('moduleRoutes', () => {
  it.each(deepLinks)('answers $url while its module is switched off instead of dropping it', ({ title, url }) => {
    render(
      <MemoryRouter initialEntries={[url]}>
        <Routes>{moduleRoutes([], MODULES)}</Routes>
      </MemoryRouter>,
    )
    expect(screen.getByRole('heading', { name: title })).toBeInTheDocument()
    expect(screen.getByText('This module is not enabled on this deployment.')).toBeInTheDocument()
  })
})
