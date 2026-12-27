import { cn } from '@/lib/utils'

// NavCount is a top-bar count pill. A highlighted one takes the accent and a
// gentle pulse (e.g. unacknowledged inbox items); zero renders nothing.
export function NavCount({ count, highlight }: { count?: number; highlight?: boolean }) {
  if (count === undefined || count <= 0) return null
  return (
    <span
      className={cn(
        'rounded-full px-1.5 py-px type-meta font-semibold',
        highlight ? 'rd-inbox-alert bg-primary text-primary-foreground' : 'bg-surface-inset text-text-faint',
      )}
    >
      {count}
    </span>
  )
}
