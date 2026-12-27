import type { Message } from '@/api/types'
import { keyHint, LIST_SCOPE, MESSAGES_SCOPE, useKeyState, vimKeys } from '@/lib/keymap'
import { cn } from '@/lib/utils'

export type Hint = [commands: string[], label: string]

const INSERT: Hint[] = [[['composer.leave'], 'leave']]
const ON_MESSAGE: Hint[] = [
  [['messages.next', 'messages.prev'], 'move'],
  [['copy'], 'copy'],
  [['message.quote'], 'quote'],
  [['message.edit'], 'edit yours'],
  [['message.open'], 'open'],
  [['find.open'], 'find'],
  [['composer.focus'], 'write'],
  [['messages.leave'], 'done'],
]
const ON_LIST: Hint[] = [
  [['chats.next', 'chats.prev'], 'move'],
  [['chats.first', 'chats.last'], 'first / last'],
  [['chats.filter'], 'filter'],
  [['chat.done'], 'done'],
  [['messages.enter'], 'messages'],
]
const NORMAL: Hint[] = [
  [['composer.focus'], 'write'],
  [['messages.enter'], 'messages'],
  [['chats.focus'], 'chats'],
  [['chat.done'], 'done'],
  [['messages.first', 'messages.last'], 'first / latest'],
  [['help.open'], 'every key'],
]
// The new-chat page has no messages to move through.
const HOME: Hint[] = [
  [['composer.focus'], 'write'],
  [['chats.next', 'chats.prev'], 'chats'],
  [['chats.focus'], 'chat list'],
  [['help.open'], 'every key'],
]

// ModeLine sits under the message box, like vim's: INSERT while typing, NORMAL otherwise, and the
// keys that do something from here. Without vim keys it shows only what Enter does.
export function ModeLine({ home = false, send }: { home?: boolean; send: string }) {
  const on = vimKeys.use()
  const { typing, scope, pending } = useKeyState()
  const enter = (
    <>
      <Keys keys={['⏎']} label={send} />
      <Keys keys={['⇧⏎']} label="newline" />
    </>
  )
  if (!on) {
    return (
      <div data-part="mode-line" className="mt-1.5 hidden items-center gap-3 px-1 type-meta text-text-faint md:flex">
        {enter}
      </div>
    )
  }
  const hints = typing ? INSERT : scope === MESSAGES_SCOPE ? ON_MESSAGE : scope === LIST_SCOPE ? ON_LIST : home ? HOME : NORMAL
  return (
    <div data-part="mode-line" className="mt-1.5 hidden items-center gap-3 px-1 type-meta text-text-faint md:flex">
      <span
        className={cn(
          'rounded px-1.5 py-px type-label',
          typing ? 'bg-status-running/15 text-status-running' : 'bg-surface-inset text-text-muted',
        )}
      >
        {typing ? 'INSERT' : 'NORMAL'}
      </span>
      {pending.length > 0 ? (
        <span className="type-code text-text-muted">{pending.join(' ')}…</span>
      ) : (
        <span className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-0.5">
          {typing && enter}
          {hints.map(([commands, label]) => (
            <HintKeys key={label} commands={commands} label={label} />
          ))}
        </span>
      )}
    </div>
  )
}

// CursorHint is what the keys do to the stop under the cursor, shown on it while it has one: a
// message's own, else the hints given, else a "What I did"'s.
export function CursorHint({ message, hints: given }: { message?: Message; hints?: Hint[] }) {
  const on = vimKeys.use()
  if (!on) return null
  const hints: Hint[] = message
    ? [
        [['copy'], 'copy'],
        [['message.quote'], 'quote'],
        ...(message.role === 'user' ? ([[['message.edit'], 'edit']] as Hint[]) : []),
      ]
    : (given ?? [
        [['message.open'], 'all steps'],
        [['copy'], 'copy'],
      ])
  return (
    <span
      aria-hidden
      className="pointer-events-none absolute -top-2.5 right-3 z-10 hidden items-center gap-2 rounded-md border border-border-hairline bg-surface-panel px-1.5 py-0.5 type-meta text-text-faint shadow-sm group-focus-visible/msg:flex"
    >
      {hints.map(([commands, label]) => (
        <HintKeys key={label} commands={commands} label={label} />
      ))}
    </span>
  )
}

function HintKeys({ commands, label }: { commands: string[]; label: string }) {
  const keys = commands.map(keyHint).filter((k): k is string => !!k)
  if (keys.length === 0) return null
  return <Keys keys={keys} label={label} />
}

function Keys({ keys, label }: { keys: string[]; label: string }) {
  return (
    <span className="flex items-center gap-1 whitespace-nowrap">
      {keys.map((k) => (
        <kbd key={k} className="rounded border border-border-hairline px-1 type-code text-text-muted">
          {k}
        </kbd>
      ))}
      {label}
    </span>
  )
}
