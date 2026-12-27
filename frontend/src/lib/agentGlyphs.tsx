import type { AgentGlyph } from '@/modules/types'
import { cn } from '@/lib/utils'

// The mark of an agent this deployment does not serve (a running chat whose module is off).
export const UnknownGlyph: AgentGlyph = ({ size, className }) => (
  <svg viewBox="0 0 24 24" width={size} height={size} aria-hidden className={cn('flex-none text-text-faint', className)}>
    <circle cx="12" cy="12" r="7" stroke="currentColor" strokeWidth={2.1} fill="none" />
  </svg>
)
