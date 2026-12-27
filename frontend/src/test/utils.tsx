import type { ReactElement, ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render } from '@testing-library/react'
import { onTestFinished } from 'vitest'
import { readRuntimeConfig, type RuntimeConfig } from '@/lib/runtimeConfig'

// Retries and refetches turn an assertion failure into a timeout, so tests get
// a client that does neither.
export function testQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, refetchOnWindowFocus: false, gcTime: 0 },
      mutations: { retry: false },
    },
  })
}

export function renderWithProviders(ui: ReactElement, client = testQueryClient()) {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
  return { client, ...render(ui, { wrapper }) }
}

// setRuntimeConfig overlays the setup's runtime config for one test.
export function setRuntimeConfig(patch: Partial<RuntimeConfig>) {
  const el = document.getElementById('poseidon-runtime-config')!
  const before = el.textContent
  el.textContent = JSON.stringify({ ...readRuntimeConfig(), ...patch })
  onTestFinished(() => {
    el.textContent = before
  })
}
