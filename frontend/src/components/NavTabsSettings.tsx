import { ArrowDown, ArrowUp } from 'lucide-react'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import {
  layoutGroups,
  moveNavEntry,
  NAV_ROOT,
  navGroupTargets,
  navLayoutIsDefault,
  navTab,
  navTabMovable,
  placeNavTab,
  resetNavLayout,
  setNavTabShown,
  setNavTabsShown,
  showAllNavTabs,
  usePermittedNav,
  useHiddenNavTabs,
  useNavLayout,
  type NavGroup,
  type NavTab,
} from '@/lib/navTabs'
import { cn } from '@/lib/utils'

// The rail as this reader arranged it: each entry in order with its pages, a switch to keep each
// page and a picker for where it sits. Hiding one keeps its route reachable by URL.
export function NavTabsSettings() {
  const hidden = useHiddenNavTabs()
  const { tabs, groups } = usePermittedNav()
  const layout = useNavLayout()
  const shown = tabs.filter((tab) => !hidden.has(tab.id)).length
  const entries = layoutGroups(layout, groups).filter((g) => g.tabs.length > 0)

  return (
    <div className="divide-y divide-border-hairline rounded-xl border border-border-hairline">
      <div className="flex items-center gap-3 px-4 py-2.5">
        <span className="flex-1 type-meta text-text-muted">
          {shown} of {tabs.length} shown
        </span>
        <HeaderButton onClick={resetNavLayout} disabled={navLayoutIsDefault(layout)}>
          Reset layout
        </HeaderButton>
        <HeaderButton onClick={showAllNavTabs} disabled={shown === tabs.length}>
          Show all
        </HeaderButton>
      </div>
      {entries.map((entry, i) => (
        <EntryRows
          key={entry.id}
          entry={entry}
          hidden={hidden}
          first={i === 0}
          last={i === entries.length - 1}
        />
      ))}
    </div>
  )
}

function HeaderButton({ onClick, disabled, children }: { onClick: () => void; disabled: boolean; children: React.ReactNode }) {
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={disabled}
      className="rounded-md px-2 py-1 type-ui font-medium text-text-muted hover:bg-surface-hover hover:text-text-strong disabled:pointer-events-none disabled:opacity-40"
    >
      {children}
    </button>
  )
}

function EntryRows({ entry, hidden, first, last }: { entry: NavGroup; hidden: ReadonlySet<string>; first: boolean; last: boolean }) {
  const tabs = entry.tabs.map(navTab)
  const shown = tabs.filter((t) => !hidden.has(t.id)).length
  const order = <OrderButtons label={entry.label} id={entry.id} first={first} last={last} />
  // A one-page entry needs no second row; its page's row is the entry's.
  if (tabs.length === 1) return <Row tab={tabs[0]} shown={!hidden.has(tabs[0].id)} order={order} />
  const Icon = entry.icon
  return (
    <div>
      <div className="flex items-center gap-3 bg-surface-inset/50 px-4 py-2.5">
        <span className={cn('flex-none', shown > 0 ? 'text-text-body' : 'text-text-faint')}>
          <Icon size={16} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate type-ui font-semibold text-text-strong">{entry.label}</div>
          <p className="mt-0.5 type-meta text-text-faint">
            {shown} of {tabs.length} shown
          </p>
        </div>
        {order}
        <Switch
          checked={shown > 0}
          onCheckedChange={(on) => setNavTabsShown(entry.tabs, on)}
          label={`${entry.label} group`}
        />
      </div>
      <div className="divide-y divide-border-hairline">
        {tabs.map((tab) => (
          <Row key={tab.id} tab={tab} shown={!hidden.has(tab.id)} nested />
        ))}
      </div>
    </div>
  )
}

function OrderButtons({ label, id, first, last }: { label: string; id: string; first: boolean; last: boolean }) {
  const cls =
    'flex size-7 flex-none items-center justify-center rounded-md text-text-muted hover:bg-surface-hover hover:text-text-strong disabled:pointer-events-none disabled:opacity-30'
  return (
    <div className="flex flex-none">
      <button type="button" aria-label={`Move ${label} up`} title="Move up" disabled={first} onClick={() => moveNavEntry(id, -1)} className={cls}>
        <ArrowUp size={14} />
      </button>
      <button type="button" aria-label={`Move ${label} down`} title="Move down" disabled={last} onClick={() => moveNavEntry(id, 1)} className={cls}>
        <ArrowDown size={14} />
      </button>
    </div>
  )
}

function Row({ tab, shown, nested, order }: { tab: NavTab; shown: boolean; nested?: boolean; order?: React.ReactNode }) {
  const Icon = tab.icon
  return (
    <div className={cn('flex items-center gap-3 py-2.5 pr-4', nested ? 'pl-10' : 'pl-4')}>
      <span className={cn('flex-none', shown ? 'text-text-body' : 'text-text-faint')}>
        <Icon size={16} />
      </span>
      <div className="min-w-0 flex-1">
        <div className="truncate type-ui font-medium text-text-strong">{tab.label}</div>
        <p className="mt-0.5 truncate type-code text-text-faint">{tab.path}</p>
      </div>
      {navTabMovable(tab.id) && <PlacePicker tab={tab} />}
      {order}
      <Switch checked={shown} onCheckedChange={(on) => setNavTabShown(tab.id, on)} label={`${tab.label} tab`} />
    </div>
  )
}

// PlacePicker moves a page into another group, or to the top level as a rail entry of its own.
function PlacePicker({ tab }: { tab: NavTab }) {
  const layout = useNavLayout()
  const at = layoutGroups(layout).find((g) => g.tabs.includes(tab.id))
  const value = at && at.id.startsWith('tab:') ? NAV_ROOT : (at?.id ?? NAV_ROOT)
  return (
    <Select value={value} onValueChange={(to) => placeNavTab(tab.id, to)}>
      <SelectTrigger size="sm" aria-label={`Where ${tab.label} sits`} className="w-[112px] flex-none">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value={NAV_ROOT}>Top level</SelectItem>
        {navGroupTargets().map((g) => (
          <SelectItem key={g.id} value={g.id}>
            In {g.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
