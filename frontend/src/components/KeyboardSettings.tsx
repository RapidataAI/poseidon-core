import { ShortcutList } from '@/components/ShortcutList'
import { Switch } from '@/components/ui/switch'
import { vimKeys } from '@/lib/keymap'

export function KeyboardSettings() {
  const on = vimKeys.use()
  return (
    <div className="space-y-4">
      <label className="flex items-center gap-3 rounded-xl border border-border-hairline px-4 py-3">
        <span className="min-w-0 flex-1 type-ui text-text-body">
          Vim keys on this device
          <span className="block type-meta text-text-muted">
            Off, only ?, c, j, k, r and the ⌘ shortcuts are left, and Esc no longer leaves the message box.
          </span>
        </span>
        <Switch checked={on} onCheckedChange={vimKeys.set} label="Vim keys" />
      </label>
      <div className="rounded-xl border border-border-hairline px-4 py-3">
        <ShortcutList all />
      </div>
    </div>
  )
}
