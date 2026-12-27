import { Link } from 'react-router-dom'
import { Search, SquarePen } from 'lucide-react'
import { ChatList } from '@/components/ChatList'
import { Sidebar } from '@/components/Sidebar'
import { setSidebarTab, useSidebarTab, useSidebarView } from '@/lib/sidebarView'
import { cn } from '@/lib/utils'
import { shellSlot } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { ShowRailButton } from './TideChatActions'

// TideChatPane is the Tide layout's chat column: ⌘K, whose chats to show, then the compact list
// with what needs you lifted to the top, over the keys that drive it.
export function TideChatPane({ onPalette }: { onPalette: () => void }) {
  // The tabs are the rules' (Settings › Sidebar): each counts its top-level chats.
  const picked = useSidebarTab()
  const { data } = useSidebarView(picked)
  const tabs = data?.tabs ?? []
  const tab = tabs.some((t) => t.id === picked) ? picked : (data?.tab ?? '')
  const header = (
    <div className="flex flex-col gap-2 px-3 pb-1 pt-3">
      <ShowRailButton />
      {shellSlot('AfterBrand').map(({ id, Component }) => (
        <SlotBoundary key={id} moduleId={id} slot="AfterBrand">
          <Component />
        </SlotBoundary>
      ))}
      <button
        type="button"
        onClick={onPalette}
        className="flex w-full items-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-2.5 py-2 text-left type-ui text-text-faint hover:border-border-strong hover:text-text-muted"
      >
        <Search size={14} className="flex-none" />
        <span className="min-w-0 flex-1 truncate">Jump to a chat or run a command</span>
        <kbd className="flex-none rounded border border-border-hairline px-1 type-code">⌘K</kbd>
      </button>
      <div className="flex items-center gap-1">
        <div role="tablist" aria-label="Whose chats" className="flex min-w-0 flex-1 items-center gap-0.5">
          {tabs.map((t) => (
            <button
              key={t.id}
              type="button"
              role="tab"
              aria-selected={tab === t.id}
              onClick={() => setSidebarTab(t.id)}
              className={cn(
                'rounded-md px-2 py-1 type-ui font-medium',
                tab === t.id ? 'bg-surface-inset text-text-strong' : 'text-text-muted hover:text-text-strong',
              )}
            >
              {t.title} <span className="type-meta text-text-faint">{t.count}</span>
            </button>
          ))}
        </div>
        <Link
          to="/"
          aria-label="New chat (C)"
          title="New chat (C)"
          className="flex size-7 flex-none items-center justify-center rounded-md bg-text-strong text-surface-app hover:opacity-90"
        >
          <SquarePen size={14} />
        </Link>
      </div>
    </div>
  )
  const footer = (
    <div className="flex flex-none flex-wrap items-center gap-x-2 gap-y-1 border-t border-border-hairline px-3 py-2 type-meta text-text-faint">
      <Hint keys={['j', 'k']} label="move" />
      <Hint keys={['r']} label="reply" />
      <Hint keys={['⌘.']} label="zen" />
      <Hint keys={['?']} label="keys" />
    </div>
  )
  return (
    <Sidebar header={header} footer={footer}>
      <ChatList query="" tab={picked} keyboard />
    </Sidebar>
  )
}

function Hint({ keys, label }: { keys: string[]; label: string }) {
  return (
    <span className="flex items-center gap-1">
      {keys.map((k) => (
        <kbd key={k} className="rounded border border-border-hairline px-1 type-code text-text-muted">
          {k}
        </kbd>
      ))}
      {label}
    </span>
  )
}
