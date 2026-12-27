import { Mic } from 'lucide-react'

import { useDictation } from '@/lib/useDictation'
import { cn } from '@/lib/utils'

/**
 * Dictation toggle beside the composer's attach button: speech is appended to
 * the draft, which the reader edits and sends like anything they typed.
 *
 * Renders nothing where the browser has no speech engine — a control whose only
 * answer is "not supported here" is worse than no control.
 */
export function MicButton({
  value,
  onChange,
  disabled,
  className,
}: {
  value: string
  onChange: (next: string) => void
  disabled?: boolean
  className?: string
}) {
  const { supported, listening, error, toggle } = useDictation(value, onChange)
  if (!supported) return null

  return (
    <button
      type="button"
      onClick={toggle}
      disabled={disabled}
      aria-label={listening ? 'Stop dictation' : 'Dictate'}
      aria-pressed={listening}
      title={error ?? (listening ? 'Listening — click to stop' : 'Dictate')}
      className={cn(
        'flex-none rounded-lg p-2 hover:bg-surface-hover disabled:opacity-40',
        listening
          ? 'animate-pulse text-status-failed'
          : error
            ? 'text-status-failed'
            : 'text-text-muted hover:text-text-strong',
        className,
      )}
    >
      <Mic size={16} />
    </button>
  )
}
