import { describe, expect, it } from 'vitest'
import { parsePatch } from '@/lib/lineDiff'
import { lineHtml } from './diffHighlight'
import { highlightPatch, HLJS_NAME, type DiffLang } from './diffShiki'

const classes = (html = '') => new Set([...html.matchAll(/class="([^"]+)"/g)].flatMap((m) => m[1].split(' ')))
const dom = (html = '') => {
  const div = document.createElement('div')
  div.innerHTML = html
  return div
}

const SAMPLE: Record<DiffLang, string> = {
  typescript: 'const a: number = 1',
  tsx: 'const a: number = 1',
  javascript: 'const a = 1',
  jsx: 'const a = 1',
  go: 'func main() {}',
  python: 'def f(): return 1',
  rust: 'fn main() { let x = 1; }',
  csharp: 'public class A { int x = 1; }',
  yaml: 'key: true',
  json: '{"a": 1}',
  jsonc: '{"a": 1}',
  sql: 'SELECT 1 FROM t',
  shellscript: 'if true; then echo hi; fi',
  docker: 'FROM alpine:3.20',
  markdown: '# Heading',
  css: '.a { color: red; }',
  scss: '$a: 1; .b { color: red; }',
  html: '<div id="a">hi</div>',
  xml: '<root id="a">hi</root>',
  proto: 'message Foo { string a = 1; }',
  hcl: 'key = "val"',
  terraform: 'key = "val"',
  toml: 'key = "val"',
  make: 'all:\n\techo hi',
  ini: '[sec]\nkey = 1',
  diff: '+added line',
  swift: 'func f() -> Int { return 1 }',
  kotlin: 'fun f(): Int = 1',
  java: 'public class A { int x = 1; }',
  c: 'int main(void) { return 0; }',
  cpp: 'int main() { return 0; }',
  ruby: 'def f; 1; end',
  php: '<?php function f() { return 1; }',
}

describe('highlightPatch', () => {
  it('colours every line of a block comment and leaves blank lines empty', async () => {
    const patch = ['@@ -1,5 +1,6 @@', ' /**', '- * the old cap', '+ * the new cap', '+', '+ * and why', '  */', ' const a = 1'].join('\n')
    const hl = await highlightPatch(patch, 'typescript')
    for (const no of [1, 2, 4, 5]) expect(classes(hl.new.get(no)), `new line ${no}`).toContain('hljs-comment')
    expect(hl.new.get(3)).toBe('')
    expect(classes(hl.old.get(2))).toContain('hljs-comment')
    expect(classes(hl.new.get(6))).toContain('hljs-keyword')
  })

  it('draws an unchanged line from the new side', async () => {
    const patch = ['@@ -1,2 +1,2 @@', '-/* still open', '+// closed', ' const a = 1'].join('\n')
    const hl = await highlightPatch(patch, 'typescript')
    const same = parsePatch(patch)[0].lines[2]
    expect(classes(hl.old.get(2))).toContain('hljs-comment')
    expect(classes(lineHtml(hl, same))).toContain('hljs-keyword')
  })

  it('keeps colouring later lines when a hunk opens with an illegal fragment (ignoreIllegals)', async () => {
    // Leading stray token would abort hljs without ignoreIllegals: true.
    const patch = ['@@ -0,0 +1,2 @@', '+trailing },', '+{"ok": 42}'].join('\n')
    const hl = await highlightPatch(patch, 'json')
    expect(classes(hl.new.get(2))).toContain('hljs-attr')
    expect(classes(hl.new.get(2))).toContain('hljs-number')
  })

  it('escapes the code it colours', async () => {
    const code = 'const s = "<script>alert(1)</script>" && a < b'
    const html = (await highlightPatch(`@@ -0,0 +1 @@\n+${code}`, 'typescript')).new.get(1)
    expect(html).not.toContain('<script')
    expect(dom(html).textContent).toBe(code)
    expect(dom(html).querySelector('script')).toBeNull()
  })

  it('draws a minified line whole without tokenizing it', async () => {
    const long = 'a+'.repeat(2000)
    const html = (await highlightPatch(`@@ -0,0 +1 @@\n+${long}`, 'javascript')).new.get(1)
    expect(html).not.toContain('hljs-')
    expect(dom(html).textContent).toBe(long)
  })

  it('registers and highlights every DiffLang id', async () => {
    for (const lang of Object.keys(HLJS_NAME) as DiffLang[]) {
      const patch = `@@ -0,0 +1,${SAMPLE[lang].split('\n').length} @@\n${SAMPLE[lang].split('\n').map((l) => `+${l}`).join('\n')}`
      const hl = await highlightPatch(patch, lang)
      const joined = [...hl.new.values()].join('\n')
      expect(joined, lang).toContain('hljs-')
      expect(dom([...hl.new.values()].join('\n')).textContent, lang).toBe(SAMPLE[lang])
    }
  })
})
