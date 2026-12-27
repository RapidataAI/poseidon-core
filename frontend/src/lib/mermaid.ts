import { createContext, useEffect, useId, useState, type ReactNode } from 'react'
import { useTheme } from '@/lib/theme'

// mermaid.render shares one parser, so renders queue instead of racing.
let queue: Promise<unknown> = Promise.resolve()
// The last SVG per scheme and source, so a diagram that remounts shows at once.
const drawn = new Map<string, string>()

function drawMermaid(id: string, source: string, dark: boolean): Promise<string> {
  const next = queue.then(async () => {
    const { default: mermaid } = await import('mermaid')
    const fontFamily = getComputedStyle(document.documentElement).getPropertyValue('--font-sans').trim() || 'sans-serif'
    mermaid.initialize({
      startOnLoad: false,
      securityLevel: 'strict',
      theme: dark ? 'dark' : 'neutral',
      themeVariables: { fontFamily, fontSize: '13px' },
    })
    return (await mermaid.render(id, source)).svg
  })
  queue = next.catch(() => undefined)
  return next
}

// useMermaidSvg is a fence's diagram as SVG markup for the current scheme. securityLevel strict
// sanitizes it and drops click handlers, which is what makes injecting it safe.
export function useMermaidSvg(source: string): { svg?: string; failed: boolean } {
  const { scheme } = useTheme()
  const id = 'mermaid-' + useId().replace(/[^a-zA-Z0-9]/g, '')
  const key = `${scheme}:${source}`
  const cached = drawn.get(key)
  const [out, setOut] = useState<{ key: string; svg?: string; failed?: boolean }>()
  useEffect(() => {
    if (cached) return
    let live = true
    drawMermaid(id, source, scheme === 'dark').then(
      (svg) => {
        drawn.set(key, svg)
        if (live) setOut({ key, svg })
      },
      () => live && setOut({ key, failed: true }),
    )
    return () => {
      live = false
    }
  }, [id, key, source, scheme, cached])
  if (cached) return { svg: cached, failed: false }
  if (out?.key !== key) return { failed: false }
  return { svg: out.svg, failed: !!out.failed }
}

// A surface that does more with a diagram than show it (the Changes view's comments) renders every
// ```mermaid fence under it itself; fallback is the fence as code.
export type MermaidRenderer = (source: string, fallback: ReactNode) => ReactNode
export const MermaidRendererContext = createContext<MermaidRenderer | null>(null)

// A hast node, as far as reading a fence's text needs.
export type HastNode = { type: string; tagName?: string; value?: string; properties?: { className?: unknown }; children?: HastNode[] }

function hastText(n: HastNode): string {
  return n.value ?? (n.children ?? []).map(hastText).join('')
}

// mermaidSource is the diagram a ```mermaid fence holds, read from the tree because highlighting
// may already have split its text into spans.
export function mermaidSource(pre: HastNode | undefined): string | undefined {
  const code = pre?.children?.find((c) => c.tagName === 'code')
  const classes = code?.properties?.className
  return code && Array.isArray(classes) && classes.includes('language-mermaid') ? hastText(code).replace(/\n$/, '') : undefined
}
