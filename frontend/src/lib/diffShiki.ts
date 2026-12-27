import hljs from 'highlight.js/lib/core'
import c from 'highlight.js/lib/languages/c'
import cpp from 'highlight.js/lib/languages/cpp'
import java from 'highlight.js/lib/languages/java'
import javascript from 'highlight.js/lib/languages/javascript'
import kotlin from 'highlight.js/lib/languages/kotlin'
import makefile from 'highlight.js/lib/languages/makefile'
import php from 'highlight.js/lib/languages/php'
import ruby from 'highlight.js/lib/languages/ruby'
import scss from 'highlight.js/lib/languages/scss'
import swift from 'highlight.js/lib/languages/swift'
import { CODE_LANGUAGES } from '@/lib/highlight'
import { parsePatch } from '@/lib/lineDiff'
import { escapeHtml, type FileHighlight } from './diffHighlight'

// Maps each diff grammar id to a highlight.js grammar registered on the isolated instance below.
export const HLJS_NAME = {
  typescript: 'typescript',
  tsx: 'typescript',
  javascript: 'javascript',
  jsx: 'javascript',
  go: 'go',
  python: 'python',
  rust: 'rust',
  csharp: 'csharp',
  yaml: 'yaml',
  json: 'json',
  jsonc: 'json',
  sql: 'sql',
  shellscript: 'bash',
  docker: 'dockerfile',
  markdown: 'markdown',
  css: 'css',
  scss: 'scss',
  html: 'xml',
  xml: 'xml',
  proto: 'protobuf',
  hcl: 'ini',
  terraform: 'ini',
  toml: 'ini',
  make: 'makefile',
  ini: 'ini',
  diff: 'diff',
  swift: 'swift',
  kotlin: 'kotlin',
  java: 'java',
  c: 'c',
  cpp: 'cpp',
  ruby: 'ruby',
  php: 'php',
} as const

export type DiffLang = keyof typeof HLJS_NAME

const EXTRA_LANGUAGES = { c, cpp, java, javascript, kotlin, makefile, php, ruby, scss, swift }

// Isolated instance so diff grammars never mutate highlight.js's global registry.
const hl = hljs.newInstance()
for (const [name, fn] of Object.entries({ ...CODE_LANGUAGES, ...EXTRA_LANGUAGES })) {
  hl.registerLanguage(name, fn)
}

// Lines past this (minified code) draw as plain escaped text; multiline state does not cross them.
const MAX_LINE = 1000

const TAG_OR_NL = /<span class="[\w -]*">|<\/span>|\n/g

// Splits highlight.js HTML into per-line HTML, reopening active spans lazily so empty lines stay ''.
function splitHtmlLines(html: string): string[] {
  const lines: string[] = []
  const open: string[] = []
  let emitted = 0
  let cur = ''
  let last = 0

  const appendText = (text: string) => {
    if (!text) return
    while (emitted < open.length) cur += open[emitted++]
    cur += text
  }

  for (const m of html.matchAll(TAG_OR_NL)) {
    const idx = m.index!
    appendText(html.slice(last, idx))
    const tok = m[0]
    if (tok === '\n') {
      if (emitted > 0) cur += '</span>'.repeat(emitted)
      lines.push(cur)
      cur = ''
      emitted = 0
    } else if (tok === '</span>') {
      if (emitted === open.length && emitted > 0) {
        cur += '</span>'
        emitted--
      }
      open.pop()
    } else {
      open.push(tok)
    }
    last = idx + tok.length
  }
  appendText(html.slice(last))
  if (emitted > 0) cur += '</span>'.repeat(emitted)
  lines.push(cur)
  return lines
}

// Tokenizes each hunk's old and new sides as blocks so multiline comments and strings colour right.
export async function highlightPatch(patch: string, lang: DiffLang): Promise<FileHighlight> {
  const language = HLJS_NAME[lang]
  const out = { old: new Map<number, string>(), new: new Map<number, string>() }
  for (const hunk of parsePatch(patch)) {
    for (const side of ['old', 'new'] as const) {
      const lines = hunk.lines.filter((l) => l.kind !== (side === 'old' ? 'add' : 'del'))
      if (!lines.length) continue
      const block = lines.map((l) => (l.text.length > MAX_LINE ? '' : l.text)).join('\n')
      const rows = splitHtmlLines(hl.highlight(block, { language, ignoreIllegals: true }).value)
      lines.forEach((l, i) => {
        const no = side === 'old' ? l.oldNo : l.newNo
        if (no === undefined) return
        out[side].set(no, l.text.length > MAX_LINE ? escapeHtml(l.text) : (rows[i] ?? ''))
      })
    }
  }
  return out
}
