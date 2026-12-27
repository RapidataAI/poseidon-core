import { cn } from '@/lib/utils'
import type { RestartGuard } from './restartGuard'

const stateLabel = { working: 'Working · its turn stops', waiting: 'Waiting on an answer', idle: 'Idle' }
const stateDot = { working: 'bg-accent-live animate-pulse', waiting: 'bg-status-review', idle: 'bg-text-faint' }

function ChatList({ guard }: { guard: RestartGuard }) {
  return (
    <ul className="space-y-1.5">
      {guard.chats.map((c) => (
        <li key={c.id} className="flex min-w-0 items-start gap-2">
          <span className={cn('mt-1.5 size-1.5 flex-none rounded-full', stateDot[c.state])} />
          <span className="min-w-0 flex-1">
            <span className="block truncate type-ui text-text-body" title={c.title}>
              {c.title}
              {c.self && <span className="text-text-faint"> · this chat</span>}
            </span>
            <span className={cn('block type-meta', c.state === 'working' ? 'text-status-failed' : 'text-text-faint')}>{stateLabel[c.state]}</span>
          </span>
        </li>
      ))}
      {guard.hidden > 0 && (
        <li className="type-meta text-text-faint">
          and {guard.hidden} chat{guard.hidden === 1 ? '' : 's'} you can&apos;t see
        </li>
      )}
    </ul>
  )
}

// RestartPrompt is the open ask, drawn where its button was: what the restart stops, then Cancel or go.
export function RestartPrompt({ guard, className }: { guard: RestartGuard; className?: string }) {
  const { ask } = guard
  if (!ask) return null
  const run = () => {
    guard.cancel()
    ask.run()
  }
  const total = guard.chats.length + guard.hidden
  return (
    <div className={cn('space-y-2 rounded-md border border-border-hairline bg-surface-hover p-2.5', className)}>
      <p className="type-ui text-text-body">
        <span className="font-medium text-text-strong">
          Restarts all {total} chats on {guard.vessel}.
        </span>{' '}
        {ask.detail}
      </p>
      <ChatList guard={guard} />
      <div className="flex justify-end gap-1.5">
        <button type="button" onClick={guard.cancel} className="rounded-md px-2 py-1 type-ui text-text-muted hover:bg-surface-card hover:text-text-strong">
          Cancel
        </button>
        <button type="button" onClick={run} className="rounded-md border border-border-strong bg-surface-card px-2 py-1 type-ui font-medium text-text-strong hover:border-text-faint">
          {ask.action}
        </button>
      </div>
    </div>
  )
}
