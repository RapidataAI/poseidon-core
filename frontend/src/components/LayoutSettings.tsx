import { PanelLeft, PanelTop } from 'lucide-react'
import { Switch } from '@/components/ui/switch'
import { setChrome, useChrome } from '@/lib/chrome'
import { cn } from '@/lib/utils'

// The two halves of the desktop frame as switches, the discoverable copy of the frame keys.
export function LayoutSettings() {
  const chrome = useChrome()
  return (
    <div className="divide-y divide-border-hairline rounded-xl border border-border-hairline">
      <Row
        on={chrome.topBar}
        onChange={(on) => setChrome('topBar', on)}
        icon={<PanelTop size={16} />}
        label="Nav rail"
        hint="Sections, theme, settings and account. ⌘/Ctrl + . hides everything at once."
      />
      <Row
        on={chrome.sidebar}
        onChange={(on) => setChrome('sidebar', on)}
        icon={<PanelLeft size={16} />}
        label="Chat sidebar"
        hint="New chat, search and your chat list. ⌘/Ctrl + \ toggles it; drag its right edge to resize."
      />
    </div>
  )
}

function Row({
  on,
  onChange,
  icon,
  label,
  hint,
}: {
  on: boolean
  onChange: (on: boolean) => void
  icon: React.ReactNode
  label: string
  hint: string
}) {
  return (
    <div className="flex items-center gap-3 px-4 py-3">
      <span className={cn('flex-none', on ? 'text-text-body' : 'text-text-faint')}>{icon}</span>
      <div className="min-w-0 flex-1">
        <div className="type-ui font-medium text-text-strong">{label}</div>
        <p className="mt-0.5 type-meta text-text-muted">{hint}</p>
      </div>
      <Switch checked={on} onCheckedChange={onChange} label={label} />
    </div>
  )
}
