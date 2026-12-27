/// <reference types="vitest/config" />
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import type { UserConfig } from 'vite'
import { mockApiPlugin, runtimeConfigPlugin, type MockModules } from './mock/server.js'
import { findPackageRoot, poseidonModules } from './vite-plugin.js'

export type { MockModules } from './mock/server.js'

const gateway = 'http://localhost:8080'
const pkgRoot = findPackageRoot(fileURLToPath(new URL('.', import.meta.url)))

// buildDashboardConfig is the dashboard built from modules into outDir; a deployment that compiles in
// modules of its own passes their mock routes and ids too.
export function buildDashboardConfig(modules: string[], outDir: string, mocks?: MockModules): UserConfig {
  // MOCK=1 (npm run dev:mock) swaps the gateway proxy for an in-memory mock backend.
  const useMock = process.env.MOCK === '1'
  return {
    // A served page lists the modules the local gateway runs (with MOCK, every compiled-in one); a
    // build keeps the placeholder the gateway fills in.
    plugins: [
      react(),
      tailwindcss(),
      poseidonModules(modules),
      { ...runtimeConfigPlugin(useMock ? undefined : gateway, mocks?.ids), apply: 'serve' },
      ...(useMock ? [mockApiPlugin(mocks)] : []),
    ],
    build: { outDir, emptyOutDir: true },
    // Tests run against the same aliases and plugins the app builds with, so a
    // passing test cannot be resolving different modules than production.
    test: {
      environment: 'jsdom',
      globals: true,
      setupFiles: [path.resolve(pkgRoot, 'src/test/setup.ts')],
      include: ['src/**/*.test.{ts,tsx}'],
      css: false,
    },
    server: {
      port: 5173,
      // Dev loop: Vite serves the SPA with HMR. Without MOCK, /api etc. proxy to a
      // locally-running gateway on :8080; with MOCK the in-memory backend (above)
      // owns /api so the proxy is dropped.
      proxy: useMock
        ? undefined
        : {
            '/api': gateway,
            '/sessions': gateway,
            '/auth': gateway,
            '/agent': gateway,
          },
    },
  }
}
