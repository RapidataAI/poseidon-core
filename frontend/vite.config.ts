/// <reference types="vitest/config" />
import path from 'node:path'
import { defineConfig } from 'vite'
import { buildDashboardConfig } from './vite-config.ts'

export { buildDashboardConfig } from './vite-config.ts'

// Every module this repo compiles in, in the order the dashboard's nav and chat cards follow.
export const MODULES = [
  './src/modules/claude',
  './src/modules/openrouter',
  './src/modules/dump',
  './src/modules/transcripts',
  './src/modules/memory',
  './src/modules/splits',
  './src/modules/mcp',
  './src/modules/github',
  './src/modules/write-runs',
]

// The dashboard is embedded into the Go gateway binary via //go:embed. Vite
// builds straight into the embed directory (gateway/internal/web/dist) so a
// plain `npm run build` produces what the Go build picks up — no copy step.
export default defineConfig(buildDashboardConfig(MODULES, path.resolve(import.meta.dirname, '../gateway/internal/web/dist')))
