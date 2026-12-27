// Configuration the gateway substitutes into index.html when it serves the SPA
// (gateway/internal/web/static.go). Anything that differs per environment lives
// here rather than in `import.meta.env`, because one gateway image carries one
// Vite build to every environment.

export interface RuntimeConfig {
  /** Full OTLP/HTTP traces URL the browser posts spans to. Empty = disabled. */
  otlpEndpoint: string
  /** OTEL_RESOURCE_ATTRIBUTES verbatim: "key=value,key=value". */
  resourceAttributes: string
  /** Fingerprint of the served build; empty outside the gateway. */
  buildId: string
  /** Feature modules switched on and running here. The gateway always sends it; absent, none is on. */
  modules?: string[]
  /** Feature modules switched on that failed gateway boot. */
  failedModules?: string[]
  /** The harness a chat launches on with no preference. */
  defaultHarness?: string
  /** The harnesses the gateway serves, contributed by a dashboard module or not. */
  harnesses?: ServedHarness[]
}

export interface ServedHarness {
  id: string
  /** What it launches on with no model named; '' is the pod's own default. */
  defaultModel?: string
}

const disabled: RuntimeConfig = { otlpEndpoint: '', resourceAttributes: '', buildId: '' }

function stringList(v: unknown): string[] | undefined {
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : undefined
}

export function readRuntimeConfig(): RuntimeConfig {
  const el = document.getElementById('poseidon-runtime-config')
  if (!el?.textContent) return disabled
  try {
    const parsed = JSON.parse(el.textContent) as Partial<RuntimeConfig>
    return {
      ...disabled,
      ...parsed,
      modules: stringList(parsed.modules),
      failedModules: stringList(parsed.failedModules),
      harnesses: Array.isArray(parsed.harnesses)
        ? parsed.harnesses.filter((h): h is ServedHarness => typeof h?.id === 'string' && h.id !== '')
        : undefined,
    }
  } catch {
    // The placeholder is still in place: neither the gateway nor the dev server served the page.
    // Not an error: no runtime config means every feature it gates stays off.
    return disabled
  }
}

// defaultHarness is the gateway's launch default; '' when it names none.
export function defaultHarness(): string {
  return readRuntimeConfig().defaultHarness ?? ''
}

// parseResourceAttributes decodes the OTEL_RESOURCE_ATTRIBUTES format the Go
// SDK reads on the other side of the same Helm value, so both sides label their
// spans identically. Malformed pairs are skipped rather than thrown on.
export function parseResourceAttributes(raw: string): Record<string, string> {
  const attributes: Record<string, string> = {}
  for (const pair of raw.split(',')) {
    const eq = pair.indexOf('=')
    if (eq <= 0) continue
    const key = pair.slice(0, eq).trim()
    if (!key) continue
    const value = pair.slice(eq + 1).trim()
    try {
      attributes[key] = decodeURIComponent(value)
    } catch {
      attributes[key] = value
    }
  }
  return attributes
}
