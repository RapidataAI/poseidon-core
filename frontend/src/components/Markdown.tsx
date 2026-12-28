import { Check, Copy } from 'lucide-react'
import { Children, createContext, memo, useCallback, useContext, useMemo, useRef, useState } from 'react'
import ReactMarkdown, { type Components, type Options } from 'react-markdown'
import { Link, useInRouterContext } from 'react-router-dom'
import rehypeHighlight from 'rehype-highlight'
import rehypeKatex from 'rehype-katex'
import rehypeRaw from 'rehype-raw'
import rehypeSanitize from 'rehype-sanitize'
import remarkGfm from 'remark-gfm'
import remarkMath from 'remark-math'
import 'katex/dist/katex.min.css'
import { HIGHLIGHT_OPTIONS } from '@/lib/highlight'
import { ImageSrcContext, ImageWrapContext, remarkHtmlImages } from '@/lib/markdownImages'
import { separateLateOrderedLists } from '@/lib/markdownLists'
import { normalizeMathDelimiters } from '@/lib/math'
import { cn } from '@/lib/utils'
import { markdownLink } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { MermaidDiagram } from '@/components/MermaidDiagram'
import { MermaidRendererContext, mermaidSource, type HastNode } from '@/lib/mermaid'
import { Lightbox, type GalleryImage } from '@/components/chat/Lightbox'

// linkText flattens an anchor's children to a plain string for the badge's
// accessible label — model output nests the slug as a single text node, but a
// stray <strong>/<code> wrapper shouldn't crash the flatten.
function linkText(children: React.ReactNode): string {
  return Children.toArray(children)
    .map((c) => (typeof c === 'string' || typeof c === 'number' ? String(c) : ''))
    .join('')
}

// Pre is a module-level component so a fence keeps its state (a diagram's comment drafts, focus)
// across re-renders; an inline renderer would be a new component type every time.
function Pre({ node, children }: { node?: HastNode; children?: React.ReactNode }) {
  const render = useContext(MermaidRendererContext)
  const diagram = mermaidSource(node)
  const block = <CodeBlock>{children}</CodeBlock>
  if (diagram === undefined) return block
  return render ? render(diagram, block) : <MermaidDiagram source={diagram} fallback={block} />
}

// An image inside a link stays the link's click target; a button there would be invalid HTML.
const InLinkContext = createContext(false)
const VisualizationContext = createContext(false)
const OpenImageContext = createContext<(img: HTMLImageElement) => void>(() => {})

function MarkdownImage({ node, src, alt, ...props }: React.ImgHTMLAttributes<HTMLImageElement> & { node?: unknown }) {
  void node
  const inLink = useContext(InLinkContext)
  const open = useContext(OpenImageContext)
  const resolve = useContext(ImageSrcContext)
  const wrap = useContext(ImageWrapContext)
  // A rerouted image that fails to load there loads once from its own src.
  const [refused, setRefused] = useState<string>()
  const original = typeof src === 'string' && src ? src : undefined
  const rerouted = original && refused !== original ? resolve?.(original) : undefined
  const ref = useRef<HTMLImageElement>(null)
  const expandable = !inLink && !!src
  const img = (
    <img
      {...props}
      ref={ref}
      src={rerouted ?? src}
      onError={rerouted ? () => setRefused(original) : undefined}
      onClick={expandable ? (e) => open(e.currentTarget) : undefined}
      alt={alt ?? ''}
      loading="lazy"
      referrerPolicy="no-referrer"
      data-md-image=""
      className={cn(
        'inline-block max-w-full rounded-lg [&[width]]:h-auto',
        expandable && 'cursor-zoom-in align-top [button:focus-visible+&]:ring-2 [button:focus-visible+&]:ring-ring',
      )}
    />
  )
  // The button sits beside the image, not around it: a box around it shrinks an SVG that has only a viewBox to zero width.
  const shown = expandable ? (
    <>
      <button type="button" onClick={() => ref.current && open(ref.current)} aria-label={alt ? `Expand image: ${alt}` : 'Expand image'} className="sr-only" />
      {img}
    </>
  ) : (
    img
  )
  return wrap && original ? wrap(shown, original, alt ?? '') : shown
}

function visualizationSource(href: string | undefined): string | undefined {
  if (!href) return
  try {
    const url = new URL(href, window.location.origin)
    if (url.origin !== window.location.origin || url.searchParams.has('download')) return
    if (!/^\/dump\/[\w.+-]+(?:@|%40)[\w.-]+\/(?:[\w.-]+\/)*[\w.-]+\.html$/.test(url.pathname)) return
    return url.pathname + url.search
  } catch {
    return undefined
  }
}

function Visualization({ src, label }: { src: string; label: string }) {
  const [open, setOpen] = useState(false)
  return (
    <span className="my-2 block">
      <span className="flex flex-wrap items-center gap-3">
        <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="type-ui text-primary underline">
          {open ? 'Hide preview' : 'Show preview'}<span className="sr-only">: {label}</span>
        </button>
        <a href={src} target="_blank" rel="noopener noreferrer">{label}</a>
      </span>
      {open && <iframe src={src} title={label} sandbox="allow-scripts" referrerPolicy="no-referrer" className="mt-2 block h-[min(72vh,40rem)] w-full rounded-lg border border-border-hairline" />}
    </span>
  )
}

// MarkdownLink keeps an in-app path in this tab, so the dashboard isn't opened twice. A link a
// module renders itself (a GitHub PR's live badge) becomes that; any other stays external.
function MarkdownLink({ node, href, children, ...props }: React.AnchorHTMLAttributes<HTMLAnchorElement> & { node?: unknown }) {
  void node
  const inRouter = useInRouterContext()
  const allowVisualization = useContext(VisualizationContext)
  const src = allowVisualization && props.title === 'Poseidon visualization' ? visualizationSource(href) : undefined
  if (src) return <Visualization key={src} src={src} label={linkText(children) || 'Visualization'} />
  // react-markdown strips unsupported schemes (file://, javascript:, sidecar://) to "",
  // which would otherwise render an <a href=""> that opens a duplicate dashboard tab.
  if (!href) return <>{children}</>
  if (href && inRouter && /^\/(?!\/)/.test(href)) {
    return (
      <InLinkContext.Provider value>
        <Link to={href}>{children}</Link>
      </InLinkContext.Provider>
    )
  }
  const plainLink = (
    <InLinkContext.Provider value>
      <a {...props} href={href} target="_blank" rel="noreferrer noopener">
        {children}
      </a>
    </InLinkContext.Provider>
  )
  const rich = href ? markdownLink(href) : undefined
  if (rich && href) {
    return (
      <SlotBoundary moduleId="markdownLink" slot="markdownLinks" resetKey={href} fallback={plainLink}>
        <rich.Link href={href} label={linkText(children)} />
      </SlotBoundary>
    )
  }
  return plainLink
}

// `node` is react-markdown's hast node, not a DOM attribute — spread
// it and React writes node="[object Object]" onto the element.
function MarkdownCode({ node, className, children, ...props }: React.HTMLAttributes<HTMLElement> & { node?: unknown }) {
  void node
  const inline = !className
  if (inline) {
    return (
      <code
        className="rounded bg-surface-inset px-1.5 py-0.5 type-code text-text-strong"
        {...props}
      >
        {children}
      </code>
    )
  }
  return (
    <code className={cn('type-code', className)} {...props}>
      {children}
    </code>
  )
}

// CodeBlock wraps a fenced code block and reveals a copy button on hover. The
// text is read from the rendered DOM rather than the React children so it
// captures exactly what the user sees, regardless of how react-markdown nested
// the syntax nodes.
function CodeBlock({ children }: { children: React.ReactNode }) {
  const ref = useRef<HTMLPreElement>(null)
  const [copied, setCopied] = useState(false)
  const copy = () => {
    const text = ref.current?.textContent ?? ''
    void navigator.clipboard?.writeText(text).then(() => {
      setCopied(true)
      setTimeout(() => setCopied(false), 1200)
    })
  }
  return (
    <div className="group relative">
      <button
        onClick={copy}
        aria-label="Copy code"
        className="absolute right-2 top-2 flex-none rounded border border-border-hairline bg-surface-card p-1.5 text-text-muted opacity-0 transition hover:bg-surface-hover hover:text-text-strong focus-visible:opacity-100 group-hover:opacity-100"
      >
        {copied ? <Check size={14} className="text-status-done" /> : <Copy size={14} />}
      </button>
      <pre
        ref={ref}
        data-zoom-code
        className="scroll overflow-x-auto rounded-lg bg-surface-inset p-3 type-code"
      >
        {children}
      </pre>
    </div>
  )
}

// Markdown renders assistant message text. react-markdown is escape-by-default
// (no raw HTML), so it's safe for untrusted model output; remark-gfm adds
// tables, strikethrough, task lists, and autolinks; remark-math + rehype-katex
// render $$-delimited (and, via normalizeMathDelimiters, \(..\)/\[..\]) LaTeX.
// Single-$ math is off so prices ("$5 and $10") never turn into formulas.
// Styling is via a scoped prose-ish class set tuned to the dashboard tokens.
const MATH_OPTIONS = { singleDollarTextMath: false }
const HTML_PLUGINS = [rehypeRaw, rehypeSanitize]
const REMARK_PLUGINS: Options['remarkPlugins'] = [remarkGfm, [remarkMath, MATH_OPTIONS], remarkHtmlImages]
const REHYPE_PLUGINS: Options['rehypePlugins'] = [rehypeKatex, [rehypeHighlight, HIGHLIGHT_OPTIONS]]
const REHYPE_HTML_PLUGINS: Options['rehypePlugins'] = [...HTML_PLUGINS, rehypeKatex, [rehypeHighlight, HIGHLIGHT_OPTIONS]]

// Module-level, so a re-render keeps the same component types: inline ones would remount every
// table, link and image on each render, and a description's screenshots would flash.
const COMPONENTS: Components = {
  a: MarkdownLink,
  code: MarkdownCode,
  pre: Pre,
  img: MarkdownImage,
  table: ({ children }) => (
    <div className="scroll overflow-x-auto">
      <table className="w-full border-collapse type-ui">{children}</table>
    </div>
  ),
  th: ({ children }) => (
    <th className="border border-border-hairline px-2 py-1 text-left font-semibold text-text-strong">
      {children}
    </th>
  ),
  td: ({ children }) => <td className="border border-border-hairline px-2 py-1">{children}</td>,
}

export const Markdown = memo(function Markdown({ children, html = false, visualizations = false }: { children: string; html?: boolean; visualizations?: boolean }) {
  const root = useRef<HTMLDivElement>(null)
  const [viewer, setViewer] = useState<{ images: GalleryImage[]; index: number } | null>(null)
  // ←/→ pages through every image in this block, read from the DOM in render order.
  const openImage = useCallback((clicked: HTMLImageElement) => {
    const imgs = Array.from(root.current?.querySelectorAll<HTMLImageElement>('img[data-md-image]') ?? [])
    setViewer({
      images: imgs.map((el) => ({ src: el.currentSrc || el.src, alt: el.alt })),
      index: Math.max(0, imgs.indexOf(clicked)),
    })
  }, [])
  // Kept across the lightbox's own state, so opening or paging it never re-parses the markdown.
  const body = useMemo(
    () => (
      <ReactMarkdown
        remarkPlugins={REMARK_PLUGINS}
        rehypePlugins={html ? REHYPE_HTML_PLUGINS : REHYPE_PLUGINS}
        components={COMPONENTS}
      >
        {normalizeMathDelimiters(separateLateOrderedLists(children))}
      </ReactMarkdown>
    ),
    [children, html],
  )
  return (
    <VisualizationContext.Provider value={visualizations}>
      <OpenImageContext.Provider value={openImage}>
        <div ref={root} className="space-y-2 break-words type-body text-text-body [&_a]:text-primary [&_a]:underline [&_h1]:mt-3 [&_h1]:type-title [&_h1]:text-text-strong [&_h2]:mt-3 [&_h2]:type-heading [&_h2]:text-text-strong [&_h3]:mt-2 [&_h3]:type-body [&_h3]:font-semibold [&_h3]:text-text-strong [&_strong]:font-semibold [&_strong]:text-text-strong [&_ul]:list-disc [&_ul]:pl-5 [&_ol]:list-decimal [&_ol]:pl-5 [&_blockquote]:border-l-2 [&_blockquote]:border-border-strong [&_blockquote]:pl-3 [&_blockquote]:text-text-muted [&_.katex-display]:scroll [&_.katex-display]:overflow-x-auto [&_.katex-display]:overflow-y-hidden [&_.katex-display]:py-1 [&_summary]:cursor-pointer [&_details>*:not(summary)]:ml-4 [&_sub]:type-meta">
          {body}
          {/* The viewer is portalled, but React still bubbles its clicks to whatever holds this block. */}
          <span className="contents" onClick={(e) => e.stopPropagation()}>
            <Lightbox
              images={viewer?.images ?? []}
              index={viewer?.index ?? null}
              onIndexChange={(index) => setViewer((v) => (v ? { ...v, index } : v))}
              onClose={() => setViewer(null)}
            />
          </span>
        </div>
      </OpenImageContext.Provider>
    </VisualizationContext.Provider>
  )
})
