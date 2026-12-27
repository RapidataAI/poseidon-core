export type DiffLine = { kind: 'same' | 'add' | 'del'; text: string; oldNo?: number; newNo?: number }
export type Hunk = { oldStart: number; newStart: number; lines: DiffLine[]; section?: string }

// Past this many cells the LCS table is too big for the browser; callers show both versions instead.
const MAX_CELLS = 4_000_000

// lineDiff is an LCS line diff; null when the inputs are too large to diff in the browser.
export function lineDiff(before: string, after: string): DiffLine[] | null {
  const a = before === '' ? [] : before.replace(/\n$/, '').split('\n')
  const b = after === '' ? [] : after.replace(/\n$/, '').split('\n')
  if (a.length * b.length > MAX_CELLS) return null
  const n = a.length
  const m = b.length
  const lcs = Array.from({ length: n + 1 }, () => new Uint32Array(m + 1))
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i][j] = a[i] === b[j] ? lcs[i + 1][j + 1] + 1 : Math.max(lcs[i + 1][j], lcs[i][j + 1])
    }
  }
  const out: DiffLine[] = []
  let i = 0
  let j = 0
  while (i < n || j < m) {
    if (i < n && j < m && a[i] === b[j]) {
      out.push({ kind: 'same', text: a[i], oldNo: i + 1, newNo: j + 1 })
      i++
      j++
    } else if (i < n && (j === m || lcs[i + 1][j] >= lcs[i][j + 1])) {
      out.push({ kind: 'del', text: a[i], oldNo: i + 1 })
      i++
    } else {
      out.push({ kind: 'add', text: b[j], newNo: j + 1 })
      j++
    }
  }
  return out
}

// hunks groups a diff into changed regions with `context` unchanged lines around each.
export function hunks(lines: DiffLine[], context = 3): Hunk[] {
  const ranges: [number, number][] = []
  lines.forEach((l, idx) => {
    if (l.kind === 'same') return
    const last = ranges[ranges.length - 1]
    if (last && idx - last[1] <= context * 2) last[1] = idx
    else ranges.push([idx, idx])
  })
  return ranges.map(([from, to]) => {
    const slice = lines.slice(Math.max(0, from - context), Math.min(lines.length, to + context + 1))
    const oldStart = slice.find((l) => l.oldNo)?.oldNo ?? 0
    const newStart = slice.find((l) => l.newNo)?.newNo ?? 0
    return { oldStart, newStart, lines: slice }
  })
}

// parsePatch reads a unified diff's hunks (GitHub's per-file `patch`) into numbered lines.
export function parsePatch(patch: string): Hunk[] {
  const out: Hunk[] = []
  let hunk: Hunk | undefined
  let oldNo = 0
  let newNo = 0
  for (const raw of patch.split('\n')) {
    const head = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)/.exec(raw)
    if (head) {
      oldNo = Number(head[1])
      newNo = Number(head[2])
      hunk = { oldStart: oldNo, newStart: newNo, lines: [] }
      if (head[3].trim()) hunk.section = head[3].trim()
      out.push(hunk)
      continue
    }
    if (!hunk || raw.startsWith('\\')) continue
    const text = raw.slice(1)
    if (raw.startsWith('+')) hunk.lines.push({ kind: 'add', text, newNo: newNo++ })
    else if (raw.startsWith('-')) hunk.lines.push({ kind: 'del', text, oldNo: oldNo++ })
    else hunk.lines.push({ kind: 'same', text, oldNo: oldNo++, newNo: newNo++ })
  }
  return out
}
