import { cn } from '@/lib/utils'
import type { AgentGlyph } from '@/modules/types'

export const OpenCodeGlyph: AgentGlyph = ({ size, className }) => (
  <svg viewBox="0 0 24 24" width={size} height={size} aria-hidden className={cn('flex-none text-agent-violet', className)}>
    <g stroke="currentColor" strokeWidth={2.1} strokeLinecap="round" fill="none">
      <path d="M6 7.5 11 12l-5 4.5" />
      <path d="M13.5 16.5H18" />
    </g>
  </svg>
)

