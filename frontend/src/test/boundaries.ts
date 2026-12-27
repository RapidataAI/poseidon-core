// Core reaches a feature module only through modules/registry.ts, which the Vite config fills, and a
// module never reaches another one (docs/design/modules.md). Paths are repo-relative ('/frontend/src/…').
export const SPECIFIER =
  /\bfrom\s+['"]([^'"]+)['"]|\bimport\s*\(?\s*['"`]([^'"`$]+)['"`]|\bvi\.(?:do)?[mM]ock\(\s*['"]([^'"]+)['"]|\bimport\.meta\.glob\(\s*['"]([^'"]+)['"]/g
const AUGMENTS = /\bdeclare\s+module\s+['"]([^'"]+)['"]/g
export const SRC = '/frontend/src/'
const REGISTRY = SRC + 'modules/registry'
const INSTALL = SRC + 'modules/install'
const ROUTES = SRC + 'modules/routes'
// The core preset list (`@poseidon/dashboard/modules/core`), read only by a Vite config.
const CORE = SRC + 'modules/core'
const FRAMEWORK_FILES = new Set([
  'registry', 'install', 'routes', 'slots', 'types', 'core', 'SlotBoundary', 'HookIsolation', 'hookContexts', 'virtual.d',
])
export const CORE_MODULES = /^\/frontend\/src\/modules\/([^/]+)\//

type Sources = Record<string, string>

export function specifier(m: RegExpMatchArray): string {
  return m[1] ?? m[2] ?? m[3] ?? m[4]
}

function normalizePosix(baseParts: string[], rel: string): string {
  const parts = [...baseParts]
  for (const seg of rel.split('/')) {
    if (seg === '..') parts.pop()
    else if (seg !== '.' && seg !== '') parts.push(seg)
  }
  return '/' + parts.join('/')
}

export function resolve(file: string, spec: string): string | undefined {
  if (spec.startsWith('@/')) return normalizePosix(['frontend', 'src'], spec.slice(2))
  if (spec.startsWith('@poseidon/dashboard/src/')) return normalizePosix(['frontend', 'src'], spec.slice('@poseidon/dashboard/src/'.length))
  if (spec.startsWith('@poseidon/dashboard/modules/')) {
    return normalizePosix(['frontend', 'src', 'modules'], spec.slice('@poseidon/dashboard/modules/'.length))
  }
  if (!spec.startsWith('.')) return undefined
  const parts = file.split('/').slice(1, -1)
  return normalizePosix(parts, spec)
}

// keyByRepoPath re-keys an import.meta.glob by repo path: '/…' keys sit under the Vite root (frontend/),
// relative ones under base, the globbing file's repo path.
export function keyByRepoPath(base: string, files: Sources): Sources {
  return Object.fromEntries(Object.entries(files).map(([k, v]) => [k.startsWith('/') ? '/frontend' + k : resolve(base, k)!, v]))
}

// findBoundaryViolations checks sources (module and core code) and outside (mock gateways, Storybook), where
// each of roots matches a module's directory and captures its id; files directly in src/modules are the framework.
export function findBoundaryViolations(sources: Sources, outside: Sources, roots: RegExp[]): string[] {
  const moduleDir = (path: string) => roots.map((r) => path.match(r)).find(Boolean)
  const moduleOf = (path: string) => moduleDir(path)?.[1]
  const out: string[] = []
  for (const [file, text] of Object.entries(sources)) {
    if (file.endsWith('/boundaries.test.ts')) continue
    const from = moduleOf(file)
    for (const m of text.matchAll(SPECIFIER)) {
      if (specifier(m) === 'virtual:poseidon/modules' && file !== INSTALL + '.ts' && !/\.test\.tsx?$/.test(file)) {
        out.push(`${file} imports virtual:poseidon/modules; go through modules/registry.ts`)
      }
      const target = resolve(file, specifier(m))
      if (!target) continue
      const bare = target.replace(/\.tsx?$/, '')
      const directModule = moduleOf(target)
      const indexModule = moduleOf(bare + '/')
      const to = directModule ?? (indexModule && !FRAMEWORK_FILES.has(indexModule) ? indexModule : undefined)
      const testInstall = bare === INSTALL && /\.test\.tsx?$/.test(file)
      const viaRegistry = bare === REGISTRY || (bare === INSTALL && !testInstall) || bare === ROUTES || bare === CORE
      if (from === undefined && to !== undefined && !file.startsWith(CORE + '.')) {
        out.push(`${file} imports module ${to} (${specifier(m)}); go through modules/registry.ts`)
      }
      if (from === undefined && bare === CORE) out.push(`${file} imports modules/core; only a Vite config lists it`)
      if (from !== undefined && ((to !== undefined && to !== from) || viaRegistry)) {
        out.push(`${file} (module ${from}) imports ${specifier(m)}; a module may not reach another module`)
      }
    }
    const dir = moduleDir(file)?.[0]
    if (dir && file === dir + 'mock.ts') {
      for (const m of text.matchAll(SPECIFIER)) {
        if (specifier(m) !== './types') out.push(`${file} imports ${specifier(m)}; a module's mock.ts takes only its ./types, as the mock gateway compiles it`)
      }
    }
    if (dir && file === dir + 'types.ts') {
      if (/^\s*import\b/m.test(text)) out.push(`${file} imports something; a module's types.ts stays import-free for the mock gateway`)
      for (const m of text.matchAll(AUGMENTS)) {
        // Core's mock compiles core modules without the @/ alias; a deployment's modules compile with its tsconfig, which has it.
        const aliased = !file.startsWith('/frontend/') && m[1] === '@/api/types'
        if (!m[1].startsWith('.') && !aliased) out.push(`${file} augments '${m[1]}'; the mock compiles it without the @/ alias, so use a relative path`)
      }
    }
  }
  for (const [file, text] of Object.entries(outside)) {
    for (const m of text.matchAll(SPECIFIER)) {
      const target = resolve(file, specifier(m))
      const found = target && moduleDir(target + '/')
      const dir = found && !FRAMEWORK_FILES.has(found[1]) ? found[0] : undefined
      if (dir && !['types', 'mock', 'types.ts', 'mock.ts'].some((f) => target === dir + f)) {
        out.push(`${file} imports ${specifier(m)}; outside src it may take only a module's types.ts or mock.ts`)
      }
    }
  }
  return out
}
