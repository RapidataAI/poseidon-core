import { useEffect, useMemo, useReducer } from 'react'
import type { DiffLine } from '@/lib/lineDiff'
import type { DiffLang } from './diffShiki'

// Sync half of diff highlighting; ./diffShiki loads lazily on the first diff so grammars stay off main.
export type FileHighlight = { old: ReadonlyMap<number, string>; new: ReadonlyMap<number, string> }

const BY_EXT: Record<string, DiffLang> = {
  ts: 'typescript',
  mts: 'typescript',
  cts: 'typescript',
  tsx: 'tsx',
  js: 'javascript',
  mjs: 'javascript',
  cjs: 'javascript',
  jsx: 'jsx',
  go: 'go',
  py: 'python',
  rs: 'rust',
  cs: 'csharp',
  yaml: 'yaml',
  yml: 'yaml',
  json: 'json',
  jsonc: 'jsonc',
  sql: 'sql',
  sh: 'shellscript',
  bash: 'shellscript',
  zsh: 'shellscript',
  md: 'markdown',
  mdx: 'markdown',
  css: 'css',
  scss: 'scss',
  html: 'html',
  xml: 'xml',
  svg: 'xml',
  csproj: 'xml',
  props: 'xml',
  targets: 'xml',
  proto: 'proto',
  hcl: 'hcl',
  tf: 'terraform',
  tfvars: 'terraform',
  toml: 'toml',
  ini: 'ini',
  cfg: 'ini',
  diff: 'diff',
  patch: 'diff',
  swift: 'swift',
  kt: 'kotlin',
  kts: 'kotlin',
  java: 'java',
  c: 'c',
  h: 'c',
  cc: 'cpp',
  cpp: 'cpp',
  cxx: 'cpp',
  hpp: 'cpp',
  hh: 'cpp',
  rb: 'ruby',
  php: 'php',
}

export function diffLanguage(path: string): DiffLang | undefined {
  const base = path.slice(path.lastIndexOf('/') + 1)
  if (/^Dockerfile/.test(base) || base.endsWith('.dockerfile')) return 'docker'
  if (base === 'Makefile' || base.endsWith('.mk')) return 'make'
  const ext = base.includes('.') ? base.slice(base.lastIndexOf('.') + 1).toLowerCase() : ''
  return Object.hasOwn(BY_EXT, ext) ? BY_EXT[ext] : undefined
}

const MAX_PATCH_CHARS = 300_000
const CACHE_FILES = 200

const done = new Map<string, FileHighlight>()
const failed = new Set<string>()
let queue: Promise<unknown> = Promise.resolve()

function remember(key: string, value: FileHighlight) {
  done.delete(key)
  done.set(key, value)
  if (done.size > CACHE_FILES) done.delete(done.keys().next().value!)
}

function rememberFailed(key: string) {
  failed.delete(key)
  failed.add(key)
  if (failed.size > CACHE_FILES) failed.delete(failed.values().next().value!)
}

// Per-line highlighted HTML once loaded, undefined (draw plain text) until then.
export function useDiffHighlight(path: string, patch: string | undefined, enabled: boolean): FileHighlight | undefined {
  const lang = diffLanguage(path)
  const key = useMemo(() => (enabled && lang && patch && patch.length <= MAX_PATCH_CHARS ? `${lang}\u0000${patch}` : undefined), [enabled, lang, patch])
  const [, rerender] = useReducer((n: number) => n + 1, 0)
  const entry = key ? done.get(key) : undefined
  useEffect(() => {
    if (!key || !lang || !patch || done.has(key) || failed.has(key)) return
    let live = true
    // Highlight one file per task so scrolling a long PR never stalls on a burst.
    const task = queue.then(async () => {
      await new Promise((r) => setTimeout(r))
      if (!live || done.has(key)) return
      const { highlightPatch } = await import('./diffShiki')
      remember(key, await highlightPatch(patch, lang))
    })
    queue = task.catch(() => undefined)
    task.then(
      () => live && rerender(),
      () => {
        rememberFailed(key)
        if (live) rerender()
      },
    )
    return () => {
      live = false
    }
  }, [key, lang, patch])
  return entry
}

const ESC: Record<string, string> = { '&': '&amp;', '<': '&lt;', '>': '&gt;' }
const SAFE_OPEN = /<span class="[\w -]*">/y

export const escapeHtml = (s: string) => s.replace(/[&<>]/g, (c) => ESC[c])

// Whether html holds only balanced <span class="[\w -]*"> / </span> tags and no bare '<'.
function isSafeHtml(html: string): boolean {
  let depth = 0
  for (let lt = html.indexOf('<'); lt !== -1; lt = html.indexOf('<', lt + 1)) {
    if (html.startsWith('</span>', lt)) {
      if (--depth < 0) return false
      continue
    }
    SAFE_OPEN.lastIndex = lt
    if (!SAFE_OPEN.test(html)) return false
    depth++
  }
  return depth === 0
}

// Safe HTML for a diff row: removed lines from old, others from new; fails closed to escaped plain text.
export function lineHtml(hl: FileHighlight | undefined, line: DiffLine): string {
  const no = line.kind === 'del' ? line.oldNo : line.newNo
  const stored = no === undefined ? undefined : (line.kind === 'del' ? hl?.old : hl?.new)?.get(no)
  return stored !== undefined && isSafeHtml(stored) ? stored : escapeHtml(line.text)
}
