import { useState, type ReactNode } from 'react'
import { Pencil, Star, Trash2 } from 'lucide-react'
import { UsageBars, type UsageWindow } from '@/components/UsageBars'
import { cn } from '@/lib/utils'

// LoginRow is one agent login in a Settings credential slot: its name (onRename makes it editable on click,
// children replace it), its mode, the star that makes it the default new vessels mount, remove, and its usage.
export function LoginRow({
  label,
  mode,
  isDefault,
  onMakeDefault,
  onRemove,
  usage,
  observedAt,
  onRename,
  children,
}: {
  label: string
  mode?: string
  isDefault: boolean
  onMakeDefault: () => void
  onRemove: () => void
  usage?: UsageWindow[]
  observedAt?: string
  // Saves a new label; "" clears it. Without it the label is plain text.
  onRename?: (label: string) => void
  children?: ReactNode
}) {
  return (
    <div>
      <div
        className={cn(
          'flex h-10 items-center gap-2 rounded-lg border bg-surface-inset px-2.5',
          isDefault ? 'border-border-focus/60' : 'border-border-hairline',
        )}
      >
        <button
          type="button"
          onClick={isDefault ? undefined : onMakeDefault}
          aria-pressed={isDefault}
          aria-label={isDefault ? `${label} is the default` : `Make ${label} the default`}
          title={isDefault ? 'Default: new sessions use this login' : 'Make default for new sessions'}
          className={cn('flex-none rounded p-1', isDefault ? 'cursor-default text-status-pending' : 'text-text-faint hover:text-text-strong')}
        >
          <Star size={14} className={cn(isDefault && 'fill-current')} />
        </button>
        <div className="min-w-0 flex-1">
          {children ?? (onRename ? <EditableLabel label={label} onRename={onRename} /> : <span className="block truncate type-ui text-text-body">{label}</span>)}
        </div>
        {isDefault && <span className="flex-none type-meta text-text-muted">default</span>}
        {mode && <span className="flex-none type-meta text-text-faint">{mode}</span>}
        <button
          type="button"
          onClick={onRemove}
          aria-label={`Remove ${label}`}
          className="flex-none rounded p-1 text-text-faint hover:text-status-failed"
        >
          <Trash2 size={14} />
        </button>
      </div>
      {usage && usage.length > 0 && (
        <div className="mt-1 px-2.5">
          <UsageBars windows={usage} observedAt={observedAt} />
        </div>
      )}
    </div>
  )
}

// EditableLabel is the label as text until clicked, then an input in the same line; Enter or blur saves,
// Escape keeps the old one.
function EditableLabel({ label, onRename }: { label: string; onRename: (label: string) => void }) {
  const [draft, setDraft] = useState<string | null>(null)
  if (draft === null)
    return (
      <button
        type="button"
        onClick={() => setDraft(label)}
        title="Rename"
        aria-label={`Rename ${label}`}
        className="group/label flex max-w-full items-center gap-1.5 rounded px-1 -mx-1 text-left hover:bg-surface-hover"
      >
        <span className="truncate type-ui text-text-body">{label}</span>
        <Pencil size={12} className="flex-none text-text-faint opacity-0 group-hover/label:opacity-100 group-focus-visible/label:opacity-100" />
      </button>
    )
  const save = () => {
    const next = draft.trim()
    setDraft(null)
    if (next !== label) onRename(next)
  }
  return (
    <input
      autoFocus
      value={draft}
      maxLength={64}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={save}
      onKeyDown={(e) => {
        if (e.key === 'Enter') e.currentTarget.blur()
        if (e.key === 'Escape') setDraft(null)
      }}
      aria-label={`Label for ${label}`}
      className="h-7 w-full min-w-0 rounded border border-border-focus bg-surface-card px-1 -mx-1 type-ui text-text-body outline-none"
    />
  )
}
