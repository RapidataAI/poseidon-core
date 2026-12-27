import { type RefObject } from 'react'

import { searchEmoji, type Emoji } from '@/lib/emojiData'
import { useTextareaAutocomplete } from '@/lib/useTextareaAutocomplete'
import { cn } from '@/lib/utils'

const MAX_RESULTS = 8
// Colon at start-of-input or after whitespace followed by shortcode chars, anchored to caret.
const TRIGGER = /(?:^|\s):([a-z0-9_+-]{0,32})$/i

export function useEmojiAutocomplete(
  ref: RefObject<HTMLTextAreaElement | null>,
  value: string,
  onChange: (next: string) => void,
) {
  return useTextareaAutocomplete<Emoji>(ref, value, onChange, {
    trigger: TRIGGER,
    search: (q) => searchEmoji(q, MAX_RESULTS),
    replacement: (em) => em.char,
    keyOf: (em) => em.char,
    widthClassName: 'w-64',
    itemClassName: (active) =>
      cn(
        'flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left type-ui',
        active ? 'bg-surface-hover text-text-strong' : 'text-text-body',
      ),
    renderItem: (em) => (
      <>
        <span className="text-lg leading-none">{em.char}</span>
        <span className="truncate text-text-muted">:{em.name}:</span>
      </>
    ),
  })
}
