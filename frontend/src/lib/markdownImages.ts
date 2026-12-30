import { createContext, type ReactNode } from 'react'

// ImageSrcResolver maps a Markdown image's src to the URL to load instead; undefined keeps the src.
export type ImageSrcResolver = (src: string) => string | undefined

// ImageSrcContext reroutes the images of the Markdown below it, e.g. a PR description's through the gateway.
export const ImageSrcContext = createContext<ImageSrcResolver | null>(null)

// ImageWrapper puts something around one Markdown image, keyed by its src as written in the source.
export type ImageWrapper = (image: ReactNode, src: string, alt: string) => ReactNode

// ImageWrapContext wraps the images of the Markdown below it, e.g. comment marks on a PR description's.
export const ImageWrapContext = createContext<ImageWrapper | null>(null)

// An mdast node, as far as swapping raw HTML for images needs.
type MdNode = {
  type: string
  value?: string
  url?: string
  alt?: string | null
  title?: string | null
  children?: MdNode[]
  data?: { hProperties?: Record<string, unknown> }
}

// Images are phrasing content: under these parents they need a paragraph around them.
const FLOW_PARENTS = new Set(['root', 'blockquote', 'listItem', 'footnoteDefinition'])
const DIMENSION = /^(\d+)(?:px)?$|^\d+%$/i
const BREAK = /^<br\s*\/?>$/i
const VOID_ELEMENTS = new Set(['area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'source', 'track', 'wbr'])

// remarkHtmlImages turns raw HTML made only of <img> tags (and whitespace, <br>) into Markdown
// images, so GitHub's drag-and-drop `<img width=… src=…>` renders instead of printing as text.
export function remarkHtmlImages() {
  return (tree: MdNode) => walk(tree, 0)
}

// depth counts the inline elements open around parent's children; an <img> inside one stays raw,
// since converting it alone would print the tags around it as text.
function walk(parent: MdNode, depth: number) {
  const kids = parent.children
  if (!kids) return
  const phrasing = !FLOW_PARENTS.has(parent.type)
  if (!phrasing) depth = 0
  for (let i = 0; i < kids.length; i++) {
    const kid = kids[i]
    if (kid.type !== 'html') {
      walk(kid, depth)
      continue
    }
    const value = kid.value ?? ''
    if (phrasing) {
      if (BREAK.test(value)) {
        kids[i] = { type: 'break' }
        continue
      }
      const open = depth
      depth = afterTag(depth, value)
      if (open > 0) continue
    }
    const images = htmlImages(value)
    if (!images) continue
    const swap = phrasing ? images : [{ type: 'paragraph', children: images }]
    kids.splice(i, 1, ...swap)
    i += swap.length - 1
  }
}

// afterTag is the depth after one inline html node, which holds a single tag, comment or the like.
function afterTag(depth: number, tag: string) {
  if (tag.startsWith('</')) return Math.max(0, depth - 1)
  const name = /^<([a-z][a-z0-9-]*)/i.exec(tag)?.[1].toLowerCase()
  return name && !VOID_ELEMENTS.has(name) && !/\/\s*>$/.test(tag) ? depth + 1 : depth
}

// htmlImages reads the tags in an inert <template>, which neither loads an image nor runs a handler.
function htmlImages(html: string): MdNode[] | undefined {
  if (!/<img\b/i.test(html) || typeof document === 'undefined') return undefined
  const template = document.createElement('template')
  template.innerHTML = html
  const images: MdNode[] = []
  for (const node of Array.from(template.content.childNodes)) {
    if (node.nodeType === Node.TEXT_NODE && !node.textContent?.trim()) continue
    if (node.nodeName === 'BR') {
      images.push({ type: 'break' })
      continue
    }
    if (node.nodeName !== 'IMG') return undefined
    const el = node as Element
    const src = el.getAttribute('src')
    if (!src) return undefined
    const hProperties: Record<string, string> = {}
    for (const key of ['width', 'height']) {
      const m = DIMENSION.exec(el.getAttribute(key)?.trim() ?? '')
      if (m) hProperties[key] = m[1] ?? m[0]
    }
    images.push({ type: 'image', url: src, alt: el.getAttribute('alt') ?? '', title: el.getAttribute('title'), data: { hProperties } })
  }
  return images.some((n) => n.type === 'image') ? images : undefined
}
