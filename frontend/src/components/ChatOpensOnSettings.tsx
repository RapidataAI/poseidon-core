import { SquareTerminal } from 'lucide-react'
import { Switch } from '@/components/ui/switch'
import { opensOnTerminal } from '@/lib/stage'
import { cn } from '@/lib/utils'

export function ChatOpensOnSettings() {
  const on = opensOnTerminal.use()
  return (
    <div className="rounded-xl border border-border-hairline">
      <div className="flex items-center gap-3 px-4 py-3">
        <SquareTerminal size={16} className={cn('flex-none', on ? 'text-text-body' : 'text-text-faint')} />
        <div className="min-w-0 flex-1">
          <div className="type-ui font-medium text-text-strong">Open chats on the terminal</div>
          <p className="mt-0.5 type-meta text-text-muted">
            On, opening a chat shows its terminal, with the conversation one tab away. Off, it shows the conversation.
            A chat without a terminal always opens on the conversation, and a link to a tab still opens that tab.
          </p>
        </div>
        <Switch checked={on} onCheckedChange={opensOnTerminal.set} label="Open chats on the terminal" />
      </div>
    </div>
  )
}
