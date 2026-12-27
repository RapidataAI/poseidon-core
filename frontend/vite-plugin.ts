import { existsSync, realpathSync, statSync } from 'node:fs'
import { createRequire } from 'node:module'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Alias, AliasOptions, Plugin } from 'vite'

const VIRTUAL = 'virtual:poseidon/modules'
const RESOLVED = '\0' + VIRTUAL

// findPackageRoot walks up from fromDir to the directory holding package.json.
export function findPackageRoot(fromDir: string): string {
  let dir = path.resolve(fromDir)
  for (;;) {
    if (existsSync(path.join(dir, 'package.json'))) return dir
    const parent = path.dirname(dir)
    if (parent === dir) throw new Error(`poseidonModules: no package.json above ${fromDir}`)
    dir = parent
  }
}

const PKG_ROOT = findPackageRoot(fileURLToPath(new URL('.', import.meta.url)))
const SRC = path.join(PKG_ROOT, 'src')
const STYLES = path.join(SRC, 'index.css')
const REAL_PKG_ROOT = realpathSafe(PKG_ROOT)
const REAL_SRC = realpathSafe(SRC)
const REAL_STYLES = realpathSafe(STYLES)

// Each keeps page-wide state in its module: two copies overwrite each other's body pointer-events and focus traps.
const RADIX_SINGLETONS = ['react-dismissable-layer', 'react-focus-guards', 'react-focus-scope'].map((p) => `@radix-ui/${p}`)

// radixAliases sends every import of a singleton to the copy core's own radix-ui uses, however npm nested the others.
function radixAliases(): Record<string, string> {
  const radix = createRequire(createRequire(path.join(PKG_ROOT, 'package.json')).resolve('radix-ui'))
  return Object.fromEntries(RADIX_SINGLETONS.map((name) => [name, findPackageRoot(path.dirname(radix.resolve(name)))]))
}

type ResolveFn = (specifier: string, importer: string, opts?: { skipSelf?: boolean }) => Promise<{ id: string } | null>

// poseidonModules compiles the dashboard modules named in mods into "virtual:poseidon/modules", in
// that order. Each entry's default export is one module or a list of them (`@poseidon/dashboard/modules/core`).
export function poseidonModules(mods: string[]): Plugin {
  let root = process.cwd()
  let realRoot = realpathSafe(root)
  let hasHostAtAlias = false
  let modDirsPromise: Promise<string[]> | undefined

  const isOutsideRoot = (dir: string) =>
    !isUnder(REAL_SRC, dir) && (!isUnder(realRoot, dir) || path.relative(realRoot, dir).split(path.sep).includes('node_modules'))

  const resolveModDirs = (resolve: ResolveFn): Promise<string[]> => {
    if (!modDirsPromise) {
      modDirsPromise = resolveEntries(mods, root, resolve).catch((err) => {
        modDirsPromise = undefined
        throw err
      })
    }
    return modDirsPromise
  }

  return {
    name: 'poseidon-modules',
    // Runs post so host aliases added by user config or earlier plugins are visible before adding the default '@' alias.
    config: {
      order: 'post',
      handler: (user) => ({
        resolve: {
          alias: { ...radixAliases(), ...(normalizeAliases(user.resolve?.alias).some(matchesAtAlias) ? {} : { '@': SRC }) },
        },
        optimizeDeps: { exclude: [...new Set(['@poseidon/dashboard', ...packagesOf(mods)])] },
      }),
    },
    configResolved: (config) => {
      root = config.root
      realRoot = realpathSafe(config.root)
      hasHostAtAlias = config.resolve.alias.some((a) => matchesAtAlias(a) && a.replacement !== SRC)
    },
    buildStart: () => {
      modDirsPromise = undefined
    },
    resolveId: {
      order: 'pre',
      async handler(id, importer, opts) {
        if (id === VIRTUAL) return RESOLVED
        if (!hasHostAtAlias || !id.startsWith('@/') || !importer) return undefined
        const realImporter = realpathSafe(stripQuery(importer))
        if (!isInsidePackage(realImporter)) {
          const dirs = await resolveModDirs((s, imp, o) => this.resolve(s, imp, o))
          if (!dirs.some((d) => isOutsideRoot(d) && isUnder(d, realImporter))) return undefined
        }
        return this.resolve(path.join(SRC, id.slice(2)), importer, { ...opts, skipSelf: true })
      },
    },
    load: (id) => (id === RESOLVED ? moduleListSource(mods, root) : undefined),
    // Ahead of Tailwind's own transform, which scans only the Vite root and the dashboard's source.
    transform: {
      order: 'pre',
      filter: { id: /index\.css$/ },
      async handler(code, id) {
        if (realpathSafe(id) !== REAL_STYLES) return undefined
        const dirs = await resolveModDirs((s, imp, o) => this.resolve(s, imp, o))
        return code + formatSourceLines(dirs.filter(isOutsideRoot))
      },
    },
  }
}

async function resolveEntries(mods: string[], root: string, resolve: ResolveFn): Promise<string[]> {
  const importer = path.join(root, 'package.json')
  const out: string[] = []
  for (const m of mods) {
    const isPath = m.startsWith('.') || path.isAbsolute(m)
    const target = isPath ? path.resolve(root, m) : m
    const resolved = await resolve(target, importer, { skipSelf: true })
    if (resolved?.id && !resolved.id.startsWith('\0')) {
      out.push(realpathSafe(dirOf(stripQuery(resolved.id))))
    } else if (isPath) {
      out.push(realpathSafe(dirOf(target)))
    } else {
      throw new Error(`poseidonModules: cannot resolve module entry ${JSON.stringify(m)}`)
    }
  }
  return out
}

function formatSourceLines(dirs: string[]): string {
  return [...new Set(dirs)]
    .map((d) => `\n@source ${JSON.stringify(path.relative(REAL_SRC, d).split(path.sep).join('/'))};`)
    .join('')
}

function normalizeAliases(alias: AliasOptions | undefined): Pick<Alias, 'find' | 'replacement'>[] {
  if (!alias) return []
  if (Array.isArray(alias)) return alias
  return Object.entries(alias).map(([find, replacement]) => ({ find, replacement }))
}

function matchesAtAlias(alias: Pick<Alias, 'find'>): boolean {
  const { find } = alias
  if (typeof find === 'string') return find === '@' || find.startsWith('@/')
  const re = new RegExp(find.source, find.flags.replace(/[gy]/g, ''))
  return re.test('@') || re.test('@/') || re.test('@/x') || find.source.includes('@\\/')
}

function isUnder(base: string, target: string): boolean {
  const rel = path.relative(base, target)
  return rel === '' || (!rel.startsWith(`..${path.sep}`) && rel !== '..' && !path.isAbsolute(rel))
}

function isInsidePackage(realFile: string): boolean {
  return isUnder(REAL_PKG_ROOT, realFile) && !path.relative(REAL_PKG_ROOT, realFile).split(path.sep).includes('node_modules')
}

function stripQuery(id: string): string {
  return id.split(/[?#]/, 1)[0]
}

function realpathSafe(p: string): string {
  try {
    return realpathSync(p)
  } catch {
    return path.resolve(p)
  }
}

// dirOf is the directory a file entry sits in, so Tailwind scans its module's other files too.
function dirOf(p: string): string {
  return statSync(p, { throwIfNoEntry: false })?.isDirectory() ? p : path.dirname(p)
}

// moduleListSource resolves a relative entry against the Vite root, as a virtual module has no directory.
function moduleListSource(mods: string[], root: string): string {
  const specs = mods.map((m) => (m.startsWith('.') ? path.resolve(root, m) : m))
  const imports = specs.map((s, i) => `import m${i} from ${JSON.stringify(s)}`)
  return [...imports, `export const modules = [${specs.map((_, i) => `m${i}`).join(', ')}].flat()`, ''].join('\n')
}

// packagesOf names the packages that package entries come from, which ship source the pre-bundler must leave to Vite.
function packagesOf(mods: string[]): string[] {
  const bare = mods.filter((m) => !m.startsWith('.') && !path.isAbsolute(m))
  return [...new Set(bare.map((m) => m.split('/').slice(0, m.startsWith('@') ? 2 : 1).join('/')))]
}
