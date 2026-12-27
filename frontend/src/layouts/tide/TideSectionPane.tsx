import { Link, useLocation } from 'react-router-dom'
import { Search } from 'lucide-react'
import { NavCount } from '@/components/NavCount'
import { useNavBadges } from '@/lib/navBadges'
import { navLocate } from '@/lib/navTabs'
import { cn } from '@/lib/utils'
import { markNavVia } from '@/telemetry/routeSpans'
import { useSectionPaneGroup } from './sectionPane'
import { ShowRailButton } from './TideChatActions'

// TideSectionPane is the second column outside Chat: the open group's pages with their counts, so
// each page keeps the full stage and its own title. A one-page group and Settings get none.
export function TideSectionPane({ onPalette }: { onPalette: () => void }) {
  const { pathname } = useLocation()
  const view = useSectionPaneGroup()
  const badges = useNavBadges()
  const current = navLocate(pathname)
  if (!view) return null
  return (
    <aside
      aria-label={`${view.group.label} pages`}
      className="hidden w-[216px] flex-none flex-col border-r border-border-hairline bg-surface-panel md:flex"
    >
      <div className="flex flex-col gap-3 px-3 pb-2 pt-3">
        <ShowRailButton />
        <button
          type="button"
          onClick={onPalette}
          className="flex w-full items-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-2.5 py-2 text-left type-ui text-text-faint hover:border-border-strong hover:text-text-muted"
        >
          <Search size={14} className="flex-none" />
          <span className="min-w-0 flex-1 truncate">Jump to…</span>
          <kbd className="flex-none rounded border border-border-hairline px-1 type-code">⌘K</kbd>
        </button>
        <h2 className="px-1.5 type-title text-text-strong">{view.group.label}</h2>
      </div>
      <nav className="flex flex-col gap-0.5 px-2">
        {view.tabs.map((tab) => {
          const Icon = tab.icon
          const on = tab.id === current
          return (
            <Link
              key={tab.id}
              to={tab.path}
              aria-current={on ? 'page' : undefined}
              onClick={() => markNavVia('segment')}
              className={cn(
                'flex h-8 items-center gap-2.5 rounded-md px-2 type-ui font-medium',
                on ? 'bg-surface-active text-text-strong' : 'text-text-muted hover:bg-surface-hover hover:text-text-strong',
              )}
            >
              <Icon size={15} className={cn('flex-none', on ? 'text-accent-live' : 'text-text-faint')} />
              <span className="min-w-0 flex-1 truncate">{tab.label}</span>
              <NavCount {...(badges.tabs[tab.id] ?? {})} />
            </Link>
          )
        })}
      </nav>
    </aside>
  )
}
