import { useMermaidSvg } from '@/lib/mermaid'

// MermaidDiagram draws a ```mermaid fence; a fence mermaid can't parse stays as its source.
export function MermaidDiagram({ source, fallback }: { source: string; fallback: React.ReactNode }) {
  const { svg, failed } = useMermaidSvg(source)
  if (failed) return <>{fallback}</>
  if (!svg) return <MermaidPlaceholder />
  return (
    <div
      className="scroll overflow-x-auto rounded-lg border border-border-hairline bg-surface-card p-3 [&_svg]:mx-auto [&_svg]:h-auto [&_svg]:max-w-full"
      data-part="mermaid"
      dangerouslySetInnerHTML={{ __html: svg }}
    />
  )
}

export function MermaidPlaceholder() {
  return <div className="h-28 animate-pulse rounded-lg bg-surface-inset" aria-label="Drawing the diagram" />
}
