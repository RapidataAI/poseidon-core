import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from 'react'

import { cn } from '@/lib/utils'

interface ActiveMatch {
  start: number
  query: string
}

export interface TextareaAutocompleteConfig<T> {
  trigger: RegExp
  search: (query: string) => T[]
  replacement: (item: T) => string
  keyOf: (item: T) => string
  renderItem: (item: T, active: boolean) => ReactNode
  suppressAfterSelect?: (item: T) => string | null
  enabled?: boolean
  revision?: unknown
  widthClassName: string
  itemClassName: (active: boolean) => string
  footer?: ReactNode
}

// Generic popover autocomplete for controlled textareas. Never listens to native
// `input` (Chromium flushes synchronous setState before React's delegated onChange).
export function useTextareaAutocomplete<T>(
  ref: RefObject<HTMLTextAreaElement | null>,
  value: string,
  onChange: (next: string) => void,
  config: TextareaAutocompleteConfig<T>,
) {
  const { enabled = true, revision } = config
  const configRef = useRef(config)
  useLayoutEffect(() => {
    configRef.current = config
  })

  const [results, setResults] = useState<T[]>([])
  const [active, setActive] = useState(0)
  const [open, setOpen] = useState(false)
  const rows = useRef<(HTMLButtonElement | null)[]>([])
  const matchRef = useRef<ActiveMatch | null>(null)
  const suppressed = useRef<string | null>(null)

  const close = useCallback(() => {
    setOpen(false)
    setResults([])
    matchRef.current = null
  }, [])

  const recompute = useCallback(() => {
    const cfg = configRef.current
    const el = ref.current
    if (cfg.enabled === false || !el || el.selectionStart !== el.selectionEnd) {
      suppressed.current = null
      return close()
    }
    const caret = el.selectionStart ?? 0
    const m = el.value.slice(0, caret).match(cfg.trigger)
    if (!m) {
      suppressed.current = null
      return close()
    }
    if (suppressed.current === m[1]) return close()
    suppressed.current = null
    const found = cfg.search(m[1])
    if (!found.length) return close()
    const start = caret - m[1].length - 1
    const prev = matchRef.current
    const changed = !prev || prev.start !== start || prev.query !== m[1]
    matchRef.current = { start, query: m[1] }
    setResults(found)
    if (changed) setActive(0)
    setOpen(true)
  }, [ref, close])

  useEffect(() => {
    const el = ref.current
    if (!el) return
    const onCaret = () => recompute()
    el.addEventListener('keyup', onCaret)
    el.addEventListener('mouseup', onCaret)
    el.addEventListener('blur', close)
    return () => {
      el.removeEventListener('keyup', onCaret)
      el.removeEventListener('mouseup', onCaret)
      el.removeEventListener('blur', close)
    }
  }, [ref, recompute, close])

  useEffect(() => {
    recompute()
  }, [value, enabled, revision, recompute])

  useEffect(() => {
    rows.current[active]?.scrollIntoView({ block: 'nearest' })
  }, [active, results])

  const select = useCallback(
    (item: T) => {
      const el = ref.current
      const m = matchRef.current
      if (!el || !m) return
      const cfg = configRef.current
      const caret = el.selectionStart ?? el.value.length
      const inserted = cfg.replacement(item)
      const next = value.slice(0, m.start) + inserted + value.slice(caret)
      const nextCaret = m.start + inserted.length
      suppressed.current = cfg.suppressAfterSelect?.(item) ?? null
      onChange(next)
      close()
      requestAnimationFrame(() => {
        const e2 = ref.current
        if (!e2) return
        e2.focus()
        e2.setSelectionRange(nextCaret, nextCaret)
      })
    },
    [ref, value, onChange, close],
  )

  const onKeyDown = useCallback(
    (e: React.KeyboardEvent): boolean => {
      // Mid-IME-composition, Enter/arrows drive the candidate window (229 = pre-isComposing).
      if (e.nativeEvent.isComposing || e.keyCode === 229) return false
      if (!open || !results.length) return false
      switch (e.key) {
        case 'ArrowDown':
          e.preventDefault()
          setActive((a) => (a + 1) % results.length)
          return true
        case 'ArrowUp':
          e.preventDefault()
          setActive((a) => (a - 1 + results.length) % results.length)
          return true
        case 'Enter':
        case 'Tab':
          e.preventDefault()
          select(results[active])
          return true
        case 'Escape':
          e.preventDefault()
          suppressed.current = matchRef.current?.query ?? null
          close()
          return true
        default:
          return false
      }
    },
    [open, results, active, select, close],
  )

  const overlay =
    open && results.length ? (
      <div
        data-part="popover"
        className={cn(
          'absolute bottom-full left-0 z-50 mb-2 overflow-hidden rounded-xl border border-border-hairline bg-surface-card shadow-lg',
          config.widthClassName,
        )}
      >
        <div className="max-h-64 overflow-y-auto p-1">
          {results.map((item, i) => (
            <button
              key={config.keyOf(item)}
              type="button"
              ref={(el) => {
                rows.current[i] = el
              }}
              onMouseDown={(ev) => {
                ev.preventDefault()
                select(item)
              }}
              onMouseEnter={() => setActive(i)}
              className={config.itemClassName(i === active)}
            >
              {config.renderItem(item, i === active)}
            </button>
          ))}
        </div>
        {config.footer}
      </div>
    ) : null

  return { onKeyDown, overlay }
}
