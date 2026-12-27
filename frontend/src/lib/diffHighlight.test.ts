import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderHook, waitFor } from '@testing-library/react'
import { parsePatch, type DiffLine } from '@/lib/lineDiff'
import { diffLanguage, lineHtml, useDiffHighlight, type FileHighlight } from './diffHighlight'

const { highlightPatch } = vi.hoisted(() => ({ highlightPatch: vi.fn() }))
vi.mock('./diffShiki', () => ({ highlightPatch }))

afterEach(() => {
  highlightPatch.mockReset()
})

const html = (s: string) => {
  const div = document.createElement('div')
  div.innerHTML = s
  return div
}
const lines = (patch: string) => parsePatch(patch).flatMap((h) => h.lines)

describe('lineHtml', () => {
  const [del, add, same] = lines('@@ -4,2 +4,2 @@\n-a < b && <script>alert(1)</script>\n+a > b\n ok')

  it('is the line as escaped text until the highlight lands', () => {
    const out = lineHtml(undefined, del)
    expect(out).not.toContain('<script')
    expect(html(out).textContent).toBe(del.text)
  })

  it('reads a removed line from the old side and any other from the new', () => {
    const hl: FileHighlight = { old: new Map([[4, 'OLD4']]), new: new Map([[4, 'NEW4'], [5, 'NEW5']]) }
    expect([lineHtml(hl, del), lineHtml(hl, add), lineHtml(hl, same)]).toEqual(['OLD4', 'NEW4', 'NEW5'])
  })

  it.each([
    ['injected img tag', '<img src=x onerror=alert(1)>'],
    ['disallowed span attribute', '<span style="color:red" onclick="alert(1)">x</span>'],
    ['unbalanced span', '<span class="hljs-keyword">x'],
    ['bare less-than in text', 'a < b'],
  ])('fails closed to escaped plain text on %s', (_, badHtml) => {
    const line: DiffLine = { kind: 'add', text: '<script>x</script>', newNo: 1 }
    const hl: FileHighlight = { old: new Map(), new: new Map([[1, badHtml]]) }
    const root = html(lineHtml(hl, line))
    expect(root.querySelector('img, script')).toBeNull()
    expect(root.textContent).toBe(line.text)
  })
})

describe('diffLanguage', () => {
  it('names a grammar by file name or extension, and none for the rest', () => {
    const paths = ['Dockerfile', 'build/app.dockerfile', 'Makefile', 'infra/main.tf', 'pyproject.toml', 'src/App.tsx', 'README', 'x.constructor']
    expect(paths.map(diffLanguage)).toEqual(['docker', 'docker', 'make', 'terraform', 'toml', 'tsx', undefined, undefined])
  })
})

describe('useDiffHighlight', () => {
  const hl = (tag: string): FileHighlight => ({ old: new Map(), new: new Map([[1, tag]]) })

  it('is undefined until the highlighter returns the file, then its lines', async () => {
    highlightPatch.mockResolvedValue(hl('one'))
    const { result } = renderHook(() => useDiffHighlight('src/a.ts', '@@ -0,0 +1 @@\n+one', true))
    expect(result.current).toBeUndefined()
    await waitFor(() => expect(result.current?.new.get(1)).toBe('one'))
    expect(highlightPatch).toHaveBeenCalledWith('@@ -0,0 +1 @@\n+one', 'typescript')
  })

  it('leaves alone a file off screen, in no known language, or too big', async () => {
    renderHook(() => useDiffHighlight('src/b.ts', '@@ -0,0 +1 @@\n+b', false))
    renderHook(() => useDiffHighlight('notes.txt', '@@ -0,0 +1 @@\n+b', true))
    renderHook(() => useDiffHighlight('src/big.ts', `@@ -0,0 +1 @@\n+${'b'.repeat(300_001)}`, true))
    await new Promise((r) => setTimeout(r, 20))
    expect(highlightPatch).not.toHaveBeenCalled()
  })

  it('stays plain after a failure rather than retrying', async () => {
    highlightPatch.mockRejectedValue(new Error('chunk failed'))
    const { result, rerender } = renderHook(() => useDiffHighlight('src/d.rs', '@@ -0,0 +1 @@\n+d', true))
    await waitFor(() => expect(highlightPatch).toHaveBeenCalledTimes(1))
    rerender()
    await new Promise((r) => setTimeout(r, 20))
    expect(highlightPatch).toHaveBeenCalledTimes(1)
    expect(result.current).toBeUndefined()
  })
})
