import type { DiffLang } from './diffShiki'
import type { DiffLine } from './lineDiff'

// A function body a diff can fold: lines from..to (indices into a hunk's lines) hide under the
// signature's last line at `at`.
export type Fold = { at: number; from: number; to: number }

const BRACES = new Set<DiffLang>(['typescript', 'tsx', 'javascript', 'jsx', 'go', 'rust', 'csharp', 'swift', 'kotlin', 'java', 'c', 'cpp', 'php'])
// Strings that may run past the end of their line, by the delimiter that closes them.
const LONG_STRINGS: Partial<Record<DiffLang, string[]>> = {
  typescript: ['`'],
  tsx: ['`'],
  javascript: ['`'],
  jsx: ['`'],
  go: ['`'],
  swift: ['"""'],
  kotlin: ['"""'],
  java: ['"""'],
}
const MIN_HIDDEN = 2

// functionFolds finds the outermost function bodies in a hunk, read from its new side; a nested
// function folds with the one around it. Unbalanced braces at a hunk's edges fold nothing.
export function functionFolds(lines: DiffLine[], lang: DiffLang | undefined): Fold[] {
  if (!lang) return []
  const shown = lines.flatMap((l, i) => (l.kind === 'del' ? [] : [i]))
  const texts = shown.map((i) => lines[i].text)
  const blocks = lang === 'python' ? indentBlocks(texts) : BRACES.has(lang) ? braceBlocks(texts, lang) : []
  return blocks.flatMap(([open, close]) => {
    const at = shown[open]
    const to = shown[close]
    return to - at >= MIN_HIDDEN ? [{ at, from: at + 1, to }] : []
  })
}

type Kind = 'fn' | 'container' | 'other'

const ANNOTATIONS = /^(?:@[\w.]+(?:\([^)]*\))?\s*)+/
const MODIFIERS =
  /^(?:(?:export|default|declare|public|private|protected|internal|fileprivate|open|static|final|abstract|sealed|override|virtual|async|readonly|partial|unsafe|extern|inline|const|mutating|nonmutating|nonisolated|required|convenience|lazy|dynamic|data|inner|companion|suspend|operator|infix|tailrec|pub(?:\([^)]*\))?)\s+)*/
const CONTAINER = /^(?:class|struct|enum|interface|protocol|extension|impl|trait|mod|namespace|object|record|actor|union|module)\b/
const CONTROL =
  /^(?:if|else|for|foreach|while|do|switch|case|default|catch|try|finally|guard|defer|repeat|match|loop|select|when|lock|using|fixed|checked|unchecked|synchronized|with|return|throw|yield|await|go|unsafe|static)\b/
const ACCESSOR = /^(?:get|set|init|deinit|willSet|didSet|subscript|constructor)\b/
const FN_WORD = /\b(?:func|function|fn|fun|def)\b/
const COMPUTED = /^(?:var|val|let)\s+\w+\s*:[^=]*$/

// kindOf reads what a brace opens from the statement before it.
export function kindOf(header: string): Kind {
  const h = header.replace(/\s+/g, ' ').trim().replace(ANNOTATIONS, '')
  if (/^(?:describe|context|suite|test\.describe)\b/.test(h)) return 'container'
  if (h.endsWith('=>')) return 'fn'
  const bare = h.replace(MODIFIERS, '')
  if (CONTAINER.test(bare)) return 'container'
  if (CONTROL.test(bare)) return 'other'
  if (ACCESSOR.test(bare) || FN_WORD.test(bare)) return 'fn'
  if (/[=(,[:|&]$/.test(bare)) return 'other'
  return COMPUTED.test(bare) || bare.includes('(') ? 'fn' : 'other'
}

// braceBlocks pairs each function's { and }, skipping comments and strings. A statement ends at
// ; { or }, or at a line end with nothing left open, so Go, Swift and Kotlin read the same.
function braceBlocks(texts: string[], lang: DiffLang): [number, number][] {
  const long = LONG_STRINGS[lang] ?? []
  const out: [number, number][] = []
  const stack: { line: number; fn: boolean }[] = []
  let inFn = 0
  let stmt = ''
  let prev = ''
  let depth = 0
  let open: string | undefined
  for (let n = 0; n < texts.length; n++) {
    const t = texts[n]
    let i = 0
    while (i < t.length) {
      if (open) {
        const end = t.indexOf(open, i)
        if (end < 0) break
        i = end + open.length
        open = undefined
        continue
      }
      const c = t[i]
      if (t.startsWith('//', i)) break
      if (t.startsWith('/*', i)) {
        open = '*/'
        i += 2
        continue
      }
      const longQuote = long.find((q) => t.startsWith(q, i))
      if (longQuote) {
        open = longQuote
        stmt += '""'
        i += longQuote.length
        continue
      }
      if (c === '"' || (c === "'" && lang !== 'rust') || (c === "'" && /^'(?:\\.|[^\\'])'/.test(t.slice(i)))) {
        i = stringEnd(t, i)
        stmt += '""'
        continue
      }
      if (c === '{') {
        const header = stmt.trim() ? stmt : prev
        const fn = inFn === 0 && kindOf(header) === 'fn'
        stack.push({ line: n, fn })
        if (fn) inFn++
        stmt = prev = ''
        depth = 0
      } else if (c === '}') {
        const f = stack.pop()
        if (f?.fn) {
          inFn--
          out.push([f.line, n])
        }
        stmt = prev = ''
        depth = 0
      } else if (c === ';') {
        stmt = prev = ''
        depth = 0
      } else {
        if (c === '(' || c === '[') depth++
        else if ((c === ')' || c === ']') && depth > 0) depth--
        stmt += c
      }
      i++
    }
    if (!open && depth === 0 && stmt.trim() && !/(?:[,([=.+\-*/&|:]|->|=>)\s*$/.test(stmt)) {
      prev = stmt
      stmt = ''
    } else {
      stmt += ' '
    }
  }
  return out
}

function stringEnd(t: string, i: number): number {
  const q = t[i]
  for (let j = i + 1; j < t.length; j++) {
    if (t[j] === '\\') j++
    else if (t[j] === q) return j + 1
  }
  return t.length
}

const DEF = /^(\s*)(?:async\s+)?def\s/
const TRIPLE = /"""|'''/g

// indentBlocks is each def's body: the lines after its signature indented past it, blank lines
// between them included and those after the last one left out.
function indentBlocks(texts: string[]): [number, number][] {
  const out: [number, number][] = []
  const inString = stringLines(texts)
  for (let n = 0; n < texts.length; n++) {
    const m = inString[n] ? null : DEF.exec(texts[n])
    if (!m) continue
    const indent = m[1].length
    let end = n
    let depth = 0
    for (; end < texts.length; end++) {
      const code = texts[end].replace(/#.*$/, '')
      depth += (code.match(/[([{]/g)?.length ?? 0) - (code.match(/[)\]}]/g)?.length ?? 0)
      if (depth <= 0 && /:\s*$/.test(code)) break
    }
    let last = end
    for (let k = end + 1; k < texts.length; k++) {
      if (inString[k]) last = k
      else if (!texts[k].trim()) continue
      else if (texts[k].length - texts[k].trimStart().length > indent) last = k
      else break
    }
    if (end < texts.length && last > end) out.push([end, last])
    n = last
  }
  return out
}

// stringLines marks the lines that start inside a triple-quoted string.
function stringLines(texts: string[]): boolean[] {
  let inside = false
  return texts.map((t) => {
    const was = inside
    if ((t.match(TRIPLE)?.length ?? 0) % 2) inside = !inside
    return was
  })
}
