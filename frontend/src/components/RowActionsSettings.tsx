import { MousePointerClick } from 'lucide-react'
import { Switch } from '@/components/ui/switch'
import { slideRowActions } from '@/lib/sidebarPrefs'
import { cn } from '@/lib/utils'

export function RowActionsSettings() {
  const on = slideRowActions.use()
  return (
    <div className="rounded-xl border border-border-hairline">
      <div className="flex items-center gap-3 px-4 py-3">
        <MousePointerClick size={16} className={cn('flex-none', on ? 'text-text-body' : 'text-text-faint')} />
        <div className="min-w-0 flex-1">
          <div className="type-ui font-medium text-text-strong">Slide chat actions out from the left</div>
          <p className="mt-0.5 type-meta text-text-muted">
            On, a chat row's hover buttons slide out only when the pointer reaches the left quarter of
            its title, so the rest of the row just opens the chat. Off, hovering anywhere on the row shows them at its
            right end, in place of the time.
          </p>
        </div>
        <Switch checked={on} onCheckedChange={slideRowActions.set} label="Slide chat actions out from the left" />
      </div>
    </div>
  )
}
