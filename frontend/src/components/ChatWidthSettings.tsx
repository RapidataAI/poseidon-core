import { MoveHorizontal } from 'lucide-react'
import { Switch } from '@/components/ui/switch'
import { wideChat } from '@/lib/chatWidth'
import { cn } from '@/lib/utils'

export function ChatWidthSettings() {
  const on = wideChat.use()
  return (
    <div className="rounded-xl border border-border-hairline">
      <div className="flex items-center gap-3 px-4 py-3">
        <MoveHorizontal size={16} className={cn('flex-none', on ? 'text-text-body' : 'text-text-faint')} />
        <div className="min-w-0 flex-1">
          <div className="type-ui font-medium text-text-strong">Wide conversation</div>
          <p className="mt-0.5 type-meta text-text-muted">
            On, the conversation and the message box grow to 1120px, so tables, diagrams and code blocks scroll sideways
            less. Off, they keep the narrower 760px reading column. A pane narrower than either fills its width.
          </p>
        </div>
        <Switch checked={on} onCheckedChange={wideChat.set} label="Wide conversation" />
      </div>
    </div>
  )
}
