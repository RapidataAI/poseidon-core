// @vitest-environment node
import { mkdtempSync, mkdirSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { afterEach, describe, expect, it } from 'vitest'
import { build, type AliasOptions, type Plugin } from 'vite'
import { findPackageRoot, poseidonModules } from '../../vite-plugin.ts'

const PKG_ROOT = findPackageRoot(import.meta.dirname)
const PKG_SRC = path.join(PKG_ROOT, 'src')
const PKG_STYLES = path.join(PKG_SRC, 'index.css')
const VIRTUAL_MODS = 'virtual:' + 'poseidon/modules'

const temps: string[] = []
function makeTempDir(prefix: string): string {
  const dir = realpathSync(mkdtempSync(path.join(os.tmpdir(), prefix)))
  temps.push(dir)
  return dir
}

afterEach(() => {
  while (temps.length) rmSync(temps.pop()!, { recursive: true, force: true })
})

describe('poseidonModules', () => {
  it("bundles only core's copy of the Radix packages that hold page-wide state", async () => {
    const tmp = makeTempDir('poseidon-radix-')
    const names = ['dismissable-layer', 'focus-guards', 'focus-scope'].map((n) => `@radix-ui/react-${n}`)
    for (const name of names) {
      const nested = path.join(tmp, 'node_modules', name)
      mkdirSync(nested, { recursive: true })
      writeFileSync(path.join(nested, 'package.json'), JSON.stringify({ name, type: 'module', main: 'index.js' }))
      writeFileSync(path.join(nested, 'index.js'), 'export const nested = true\n')
    }
    const entry = path.join(tmp, 'entry.js')
    writeFileSync(entry, names.map((n, i) => `import * as m${i} from '${n}'\nconsole.log(m${i})\n`).join(''))
    const seen: string[] = []
    await build({
      root: tmp,
      logLevel: 'silent',
      build: { write: false, rollupOptions: { input: entry } },
      plugins: [poseidonModules([]), { name: 'seen', moduleParsed: ({ id }) => void seen.push(id) }],
    })
    for (const name of names) {
      const copies = seen.filter((id) => id.includes(`${name}/`))
      expect(copies).toHaveLength(1)
      expect(copies[0].startsWith(tmp)).toBe(false)
    }
  })

  it('discovers Tailwind @source for ESM-only package exports and rejects unresolvable entries', async () => {
    const tmp = makeTempDir('poseidon-esm-')
    const esmDir = path.join(tmp, 'node_modules/esm-only-mod/dist')
    mkdirSync(esmDir, { recursive: true })
    writeFileSync(path.join(tmp, 'package.json'), JSON.stringify({ name: 'host', type: 'module' }))
    writeFileSync(
      path.join(tmp, 'node_modules/esm-only-mod/package.json'),
      JSON.stringify({ name: 'esm-only-mod', type: 'module', exports: { '.': { import: './dist/index.mjs' } } }),
    )
    writeFileSync(path.join(esmDir, 'index.mjs'), 'export default { id: "esm-only" }\n')

    const entry = path.join(tmp, 'entry.js')
    writeFileSync(
      entry,
      `import ${JSON.stringify(PKG_STYLES)};\nimport { modules } from ${JSON.stringify(VIRTUAL_MODS)};\nconsole.log(modules.length);\n`,
    )

    let seenCss = ''
    await build({
      root: tmp,
      logLevel: 'silent',
      build: { write: false, rollupOptions: { input: entry } },
      plugins: [
        poseidonModules(['esm-only-mod']),
        {
          name: 'capture-css',
          transform(code, id) {
            if (id.endsWith('index.css')) {
              seenCss = code
              return ''
            }
          },
        },
      ],
    })

    const expectedRel = path.relative(realpathSync(PKG_SRC), esmDir).split(path.sep).join('/')
    expect(seenCss).toContain(`@source ${JSON.stringify(expectedRel)};`)

    await expect(
      build({
        root: tmp,
        logLevel: 'silent',
        build: { write: false, rollupOptions: { input: entry } },
        plugins: [
          poseidonModules(['does-not-exist-pkg']),
          {
            name: 'noop-css',
            transform(_code, id) {
              if (id.endsWith('index.css')) return ''
            },
          },
        ],
      }),
    ).rejects.toThrow(/cannot resolve module entry "does-not-exist-pkg"/)
  })

  it.each<{ name: string; alias?: AliasOptions; extraPlugins?: (hostSrc: string) => Plugin[] }>([
    { name: 'object string @ alias', alias: { '@': '__HOST__' } },
    { name: 'regex $1 @ alias', alias: [{ find: /^@\/(.*)$/, replacement: '__HOST__/$1' }] },
    { name: 'narrow regex @/components alias', alias: [{ find: /^@\/components\/(.*)$/, replacement: '__HOST__/components/$1' }] },
    {
      name: 'plugin-added host @ alias',
      extraPlugins: (hostSrc) => [{ name: 'host-alias-plugin', config: () => ({ resolve: { alias: { '@': hostSrc } } }) }],
    },
  ])('scopes @/ to dashboard for package and out-of-tree mods without hijacking host ($name)', async ({ name, alias, extraPlugins }) => {
    const tmp = makeTempDir('poseidon-at-')
    const hostSrc = path.join(tmp, 'src')
    const hostComp = path.join(hostSrc, 'components')
    const outOfTreeMod = path.join(tmp, 'node_modules/ext-mod')
    mkdirSync(hostComp, { recursive: true })
    mkdirSync(outOfTreeMod, { recursive: true })

    writeFileSync(path.join(tmp, 'package.json'), JSON.stringify({ name: 'host', type: 'module' }))
    writeFileSync(path.join(hostSrc, 'poseidon-modules.js'), 'export default []\n')
    writeFileSync(path.join(hostSrc, 'lib.js'), 'export const hostVal = "HOST_LIB"\n')
    writeFileSync(path.join(hostComp, 'Btn.js'), 'export const hostVal = "HOST_BTN"\n')
    writeFileSync(
      path.join(outOfTreeMod, 'package.json'),
      JSON.stringify({ name: 'ext-mod', type: 'module', exports: { '.': { import: './index.mjs' } } }),
    )
    // Out-of-tree module imports dashboard's @/lib/storage (LS_PREFIX) — must resolve to dashboard SRC, not host.
    writeFileSync(
      path.join(outOfTreeMod, 'index.mjs'),
      `import { LS_PREFIX } from '${'@'}/lib/storage';\nexport default { id: 'ext', prefix: LS_PREFIX };\n`,
    )

    const hostImport = name.includes('narrow') ? `${'@'}/components/Btn.js` : `${'@'}/lib.js`
    const expectedHost = name.includes('narrow') ? 'HOST_BTN' : 'HOST_LIB'
    const main = path.join(hostSrc, 'main.js')
    writeFileSync(
      main,
      [
        `import { hostVal } from ${JSON.stringify(hostImport)};`,
        `import { modules } from ${JSON.stringify(VIRTUAL_MODS)};`,
        `import { boolPref } from ${JSON.stringify(path.join(PKG_SRC, 'lib/boolPref.ts'))};`,
        `console.log(hostVal, modules[0].prefix, boolPref('probe', false).get());`,
      ].join('\n'),
    )

    const resolvedAlias: AliasOptions | undefined = !alias
      ? undefined
      : Array.isArray(alias)
        ? alias.map((a) => ({ ...a, replacement: a.replacement.replace('__HOST__', hostSrc) }))
        : Object.fromEntries(Object.entries(alias).map(([k, v]) => [k, v.replace('__HOST__', hostSrc)]))

    const result = await build({
      root: tmp,
      logLevel: 'silent',
      resolve: resolvedAlias ? { alias: resolvedAlias } : undefined,
      build: { write: false, rollupOptions: { input: main } },
      plugins: [
        ...(extraPlugins ? extraPlugins(hostSrc) : []),
        poseidonModules(['./src/poseidon-modules.js', 'ext-mod']),
      ],
    })
    const out = 'output' in result ? result.output[0].code : ''
    expect(out).toContain(expectedHost)
    expect(out).toContain('poseidon.')
  })

  it('keeps native @/ -> SRC for in-root modules when host only has scoped-package regex aliases', async () => {
    const tmp = makeTempDir('poseidon-scoped-pkg-')
    const modDir = path.join(tmp, 'modules/demo')
    const pkgTarget = path.join(tmp, 'scoped/target.js')
    mkdirSync(modDir, { recursive: true })
    mkdirSync(path.dirname(pkgTarget), { recursive: true })

    writeFileSync(path.join(tmp, 'package.json'), JSON.stringify({ name: 'extras-like', type: 'module' }))
    writeFileSync(pkgTarget, 'export const scoped = "SCOPED_OK"\n')
    writeFileSync(
      path.join(modDir, 'index.js'),
      `import { cn } from '${'@'}/lib/utils';\nimport { scoped } from '@scope/pkg/target.js';\nexport default { id: 'demo', out: cn(scoped) };\n`,
    )
    const entry = path.join(tmp, 'entry.js')
    writeFileSync(entry, `import { modules } from ${JSON.stringify(VIRTUAL_MODS)};\nconsole.log(modules[0].out);\n`)

    const result = await build({
      root: tmp,
      logLevel: 'silent',
      resolve: {
        alias: [
          { find: /^@scope\/pkg\/(.+)$/, replacement: `${path.join(tmp, 'scoped')}/$1` },
          { find: /^@[^@/]+\/other\/(.+)$/, replacement: `${path.join(tmp, 'scoped')}/$1` },
        ],
      },
      build: { write: false, rollupOptions: { input: entry } },
      plugins: [poseidonModules(['./modules/demo/index.js'])],
    })
    const out = 'output' in result ? result.output[0].code : ''
    expect(out).toContain('SCOPED_OK')
  })
})
