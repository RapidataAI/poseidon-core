import { describe, expect, it } from 'vitest'
import { hunks, lineDiff, parsePatch } from './lineDiff'

describe('lineDiff', () => {
  it('marks added, removed and kept lines with their numbers', () => {
    const d = lineDiff('a\nb\nc\n', 'a\nB\nc\nd\n')!
    expect(d.map((l) => `${l.kind}:${l.text}`)).toEqual(['same:a', 'del:b', 'add:B', 'same:c', 'add:d'])
    expect(d[2]).toMatchObject({ newNo: 2 })
    expect(d[1]).toMatchObject({ oldNo: 2 })
  })

  it('treats a new file as all additions', () => {
    expect(lineDiff('', 'x\ny')!.every((l) => l.kind === 'add')).toBe(true)
  })

  it('splits distant changes into hunks with context', () => {
    const before = Array.from({ length: 20 }, (_, i) => `l${i}`).join('\n')
    const after = before.replace('l1\n', 'L1\n').replace('l18', 'L18')
    const h = hunks(lineDiff(before, after)!, 2)
    expect(h).toHaveLength(2)
    expect(h[0].lines.map((l) => l.text)).toEqual(['l0', 'l1', 'L1', 'l2', 'l3'])
    expect(h[1].oldStart).toBe(17)
  })
})

describe('parsePatch', () => {
  it('numbers each side from its hunk header and skips the no-newline marker', () => {
    const h = parsePatch('@@ -10,3 +10,4 @@ func cap()\n ctx\n-old\n+new\n+added\n\\ No newline at end of file\n@@ -40 +41 @@\n-x\n+y')
    expect(h).toHaveLength(2)
    expect(h[0].lines.map((l) => [l.kind, l.oldNo, l.newNo])).toEqual([
      ['same', 10, 10],
      ['del', 11, undefined],
      ['add', undefined, 11],
      ['add', undefined, 12],
    ])
    expect(h[1]).toMatchObject({ oldStart: 40, newStart: 41 })
    expect([h[0].section, h[1].section]).toEqual(['func cap()', undefined])
  })
})
