import '@testing-library/jest-dom/vitest'
import { cleanup } from '@testing-library/react'
import { afterEach, vi } from 'vitest'

if (typeof window !== 'undefined') {
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    configurable: true,
    value: (query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    }),
  })
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// The gateway always injects the runtime config: tests start with every compiled-in module on,
// named by the module directories (vite.config.ts compiles each in).
if (typeof document !== 'undefined') {
  const compiled = Object.keys(import.meta.glob('/src/modules/*/index.{ts,tsx}')).map((p) => p.split('/')[3])
  const config = document.createElement('script')
  config.id = 'poseidon-runtime-config'
  config.type = 'application/json'
  config.textContent = JSON.stringify({ modules: compiled })
  document.body.appendChild(config)
}
