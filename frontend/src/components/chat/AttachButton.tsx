import { useRef } from 'react'
import { Plus } from 'lucide-react'
import { cn } from '@/lib/utils'

// AttachButton opens the OS file picker and hands the chosen files to the
// composer's addFiles — the same sink paste and drop feed. The <input> is
// visually hidden rather than absent: a click on the visible button forwards to
// it, which is the only way to open a picker without a real user gesture on it.
export function AttachButton({
  onFiles,
  disabled,
  className,
}: {
  onFiles: (files: Iterable<File>) => void
  disabled?: boolean
  className?: string
}) {
  const input = useRef<HTMLInputElement>(null)

  return (
    <>
      <button
        type="button"
        onClick={() => input.current?.click()}
        disabled={disabled}
        aria-label="Attach files"
        title="Attach files"
        className={cn(
          'flex-none rounded-lg p-2 text-text-muted hover:bg-surface-hover hover:text-text-strong disabled:opacity-40',
          className,
        )}
      >
        <Plus size={16} />
      </button>
      <input
        ref={input}
        type="file"
        multiple
        className="hidden"
        onChange={(e) => {
          const files = e.target.files
          if (files?.length) onFiles(files)
          // Reset so re-picking the same file fires change again.
          e.target.value = ''
        }}
      />
    </>
  )
}
