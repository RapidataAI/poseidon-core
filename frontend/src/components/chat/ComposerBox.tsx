import type { KeyboardEvent, ReactNode, RefObject } from 'react'
import { imageFilesFromDrop, imageFilesFromPaste } from '@/lib/composerImages'
import { useAutoGrow } from '@/lib/useAutoGrow'
import { useEmojiAutocomplete } from '@/lib/useEmojiAutocomplete'
import { useKeyCommand } from '@/lib/keymap'
import { cn } from '@/lib/utils'

// Bordered composer card shell that accepts dropped images (and swallows drops when disabled).
export function ComposerBox({
  onFiles,
  disabled,
  className,
  children,
}: {
  onFiles: (files: File[]) => void
  disabled?: boolean
  className?: string
  children: ReactNode
}) {
  return (
    <div
      className={cn(
        'relative rounded-2xl border border-border-hairline bg-surface-card focus-within:border-border-focus',
        className,
      )}
      onDrop={(e) => {
        const files = imageFilesFromDrop(e)
        if (!files.length) return
        e.preventDefault()
        if (!disabled) onFiles(files)
      }}
      onDragOver={(e) => {
        if (Array.from(e.dataTransfer?.types ?? []).includes('Files')) e.preventDefault()
      }}
    >
      {children}
    </div>
  )
}

// Fragment (no positioned wrapper) so autocomplete overlays anchor to ComposerBox's `relative`.
export function ComposerTextarea({
  textareaRef,
  value,
  onChange,
  onFiles,
  onSubmit,
  disabled,
  autoFocus,
  rows,
  placeholder,
  keys,
  onLeave,
  onKeyDownExtra,
  overlays,
  className,
}: {
  textareaRef: RefObject<HTMLTextAreaElement | null>
  value: string
  onChange: (value: string) => void
  onFiles: (files: File[]) => void
  onSubmit: () => void
  disabled?: boolean
  autoFocus?: boolean
  rows: number
  placeholder: string
  keys?: boolean
  onLeave?: () => void
  onKeyDownExtra?: (e: KeyboardEvent<HTMLTextAreaElement>) => boolean
  overlays?: ReactNode
  className?: string
}) {
  const emoji = useEmojiAutocomplete(textareaRef, value, onChange)
  useAutoGrow(textareaRef, value, rows)

  useKeyCommand(
    'composer.focus',
    () => {
      if (disabled) return false
      textareaRef.current?.focus()
    },
    keys,
  )
  useKeyCommand(
    'composer.leave',
    () => {
      if (document.activeElement !== textareaRef.current) return false
      textareaRef.current?.blur()
      onLeave?.()
    },
    keys,
  )

  return (
    <>
      {overlays}
      {emoji.overlay}
      <textarea
        ref={textareaRef}
        value={value}
        disabled={disabled}
        autoFocus={autoFocus}
        onChange={(e) => onChange(e.target.value)}
        onPaste={(e) => {
          if (disabled) return
          const files = imageFilesFromPaste(e)
          if (files.length) {
            e.preventDefault()
            onFiles(files)
          }
        }}
        onKeyDown={(e) => {
          // Guard IME composition so Enter commits the candidate rather than submitting.
          if (e.nativeEvent.isComposing || e.keyCode === 229) return
          if (onKeyDownExtra?.(e)) return
          if (emoji.onKeyDown(e)) return
          if (e.key === 'Enter' && !e.shiftKey) {
            e.preventDefault()
            onSubmit()
          }
        }}
        rows={rows}
        placeholder={placeholder}
        className={cn(
          'max-h-[min(320px,40vh)] w-full resize-none bg-transparent type-body text-text-strong placeholder:text-text-faint focus:outline-none',
          className,
        )}
      />
    </>
  )
}
