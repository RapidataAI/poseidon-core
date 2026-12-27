import { describe, expect, it } from 'vitest'
import remarkGfm from 'remark-gfm'
import remarkParse from 'remark-parse'
import { unified } from 'unified'
import { remarkHtmlImages } from './markdownImages'

type Node = { type: string; value?: string; url?: string; children?: Node[]; data?: { hProperties?: Record<string, string> } }

const parse = (markdown: string): Node => {
  const processor = unified().use(remarkParse).use(remarkGfm).use(remarkHtmlImages)
  return processor.runSync(processor.parse(markdown)) as unknown as Node
}

// shape keeps each node's type and what tells images, html and text apart.
const shape = (n: Node): unknown => {
  const kids = n.children?.map(shape)
  if (n.type === 'image') return { image: n.url, ...n.data?.hProperties }
  if (n.type === 'html' || n.type === 'text') return { [n.type]: n.value }
  return kids ? { [n.type]: kids } : n.type
}
const blocks = (markdown: string) => (shape(parse(markdown)) as { root: unknown[] }).root

describe('remarkHtmlImages', () => {
  it.each<[string, unknown[]]>([
    [
      '<img width="561" height="153px" alt="image" src="https://github.com/user-attachments/assets/a" onerror="alert(1)">\n<br>\n<img src="b.png" width="50%" height="tall">',
      [{ paragraph: [{ image: 'https://github.com/user-attachments/assets/a', width: '561', height: '153' }, 'break', { image: 'b.png', width: '50%' }] }],
    ],
    ['see <img src="a.png" alt="a" title="t"> here', [{ paragraph: [{ text: 'see ' }, { image: 'a.png' }, { text: ' here' }] }]],
    ['> <img src="q.png">', [{ blockquote: [{ paragraph: [{ image: 'q.png' }] }] }]],
    ['<img src="a.png"><br><img src="b.png">', [{ paragraph: [{ image: 'a.png' }, 'break', { image: 'b.png' }] }]],
    ['line one<br/>line two', [{ paragraph: [{ text: 'line one' }, 'break', { text: 'line two' }] }]],
    ...['<p align="center"><img src="a.png"></p>', '<img alt="no src">', '<!-- note --><img src="a.png">', '<details>', '<br>'].map((m): [string, unknown[]] => [m, [{ html: m }]]),
  ])('turns <img> and <br> into images and breaks, sizes kept, other HTML as it was: %j', (markdown, want) => {
    expect(blocks(markdown)).toEqual(want)
  })

  it('turns an inline <br> in a table cell into a line break', () => {
    expect(blocks('| a |\n| - |\n| x<br>y |')).toContainEqual({ table: [{ tableRow: [{ tableCell: [{ text: 'a' }] }] }, { tableRow: [{ tableCell: [{ text: 'x' }, 'break', { text: 'y' }] }] }] })
  })

  it('leaves an <img> inside an inline element raw, with the tags around it', () => {
    for (const markdown of [
      '<a href="https://x.test"><img src="https://x.test/b.svg"></a>',
      '<picture><source media="(prefers-color-scheme: dark)" srcset="d.png"><img src="l.png"></picture>',
      '<sup><img src="a.png"></sup>',
      '<a href="https://x.test">**<img src="a.png">**</a>',
    ]) {
      expect(JSON.stringify(parse(markdown)), markdown).not.toContain('"image"')
    }
    expect(blocks('<sup>x</sup> and <img src="a.png"> <span/> <img src="b.png">')).toContainEqual({
      paragraph: [{ html: '<sup>' }, { text: 'x' }, { html: '</sup>' }, { text: ' and ' }, { image: 'a.png' }, { text: ' ' }, { html: '<span/>' }, { text: ' ' }, { image: 'b.png' }],
    })
  })
})
