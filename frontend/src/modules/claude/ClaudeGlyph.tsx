import type { AgentGlyph } from '@/modules/types'
import { cn } from '@/lib/utils'

// An asterisk of four strokes.
export const ClaudeGlyph: AgentGlyph = ({ size, className }) => (
  <svg viewBox="0 0 24 24" width={size} height={size} aria-hidden className={cn('flex-none text-agent-orange', className)}>
    <g stroke="currentColor" strokeWidth={2.1} strokeLinecap="round" fill="none">
      <path d="M12 3.2v17.6" />
      <path d="M3.2 12h17.6" />
      <path d="M5.8 5.8 18.2 18.2" />
      <path d="M18.2 5.8 5.8 18.2" />
    </g>
  </svg>
)
