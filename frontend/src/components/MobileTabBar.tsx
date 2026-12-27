import { useState } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { Ellipsis, Inbox, MessageSquare } from 'lucide-react'
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { groupBadge, useNavBadges } from '@/lib/navBadges'
import { DEFAULT_NAV_LAYOUT, mobileLanding, navGroupAt, navLocate, navTab, usePermittedNav, type NavGroup, type NavGroupId, type NavGroupView, type NavTabId } from '@/lib/navTabs'
import { cn } from '@/lib/utils'
import { word } from '@/lib/wording'

// MobileTabBar is the phone shell's bottom navigation: Chat, Inbox, the mobileLanding page of each
// group that has one, and More for every other group, each lit for its whole group. A layout shows it on top-level screens only.
export function MobileTabBar() {
  const { pathname } = useLocation()
  const badges = useNavBadges()
  const { groups } = usePermittedNav()
  const current = navLocate(pathname)
  // The phone bar is fixed, so it ignores the reader's desktop layout.
  const at = navGroupAt(pathname, undefined, DEFAULT_NAV_LAYOUT)?.id
  const group = groups.find((g) => g.id === at)
  const on = (id: NavGroupId) => group?.id === id
  const landing = (g: NavGroup, tab = mobileLanding(g)) =>
    tab && <Tab key={g.id} to={tab.path} active={on(g.id)} icon={<tab.icon size={20} />} label={tab.label} />
  return (
    <>
      <MobileSubTabs group={group} current={current} />
      <nav className="flex flex-none border-t border-border-strong bg-surface-panel pb-[env(safe-area-inset-bottom)] md:hidden">
        <Tab to="/" active={on('chat')} icon={<MessageSquare size={20} />} label="Chat" />
        <Tab to="/inbox" active={on('inbox')} icon={<Inbox size={20} />} label={word('nav.inboxShort')} dot={groupBadge(badges, inboxTabs(groups)).highlight} />
        {barGroups(groups).map((g) => landing(g))}
        <MoreTab rest={moreGroups(groups)} active={!!group && !onBar(group.id, groups)} />
      </nav>
    </>
  )
}

// MobileSubTabs puts the current group's other pages one tap away, just above
// the bar. Like the bar, it ignores the reader's desktop hidden set.
function MobileSubTabs({ group, current }: { group?: NavGroup; current?: NavTabId }) {
  if (!group) return null
  const tabs = group.tabs.map(navTab)
  if (tabs.length < 2) return null
  return (
    <nav
      aria-label={`${group.label} pages`}
      className="scroll flex flex-none gap-1 overflow-x-auto border-t border-border-hairline bg-surface-panel px-3 py-1.5 md:hidden"
    >
      {tabs.map((tab) => (
        <Link
          key={tab.id}
          to={tab.path}
          aria-current={tab.id === current ? 'page' : undefined}
          className={cn(
            'flex-none whitespace-nowrap rounded-lg px-3 py-1.5 type-ui font-medium',
            tab.id === current ? 'bg-surface-active text-primary' : 'text-text-muted',
          )}
        >
          {tab.label}
        </Link>
      ))}
    </nav>
  )
}

const barGroups = (groups: NavGroup[]) => groups.filter((g) => g.mobileLanding && g.tabs.length > 0)
const onBar = (id: NavGroupId, groups: NavGroup[]) =>
  id === 'chat' || id === 'inbox' || barGroups(groups).some((g) => g.id === id)

const moreGroups = (groups: NavGroup[]): NavGroupView[] =>
  groups
    .filter((g) => g.tabs.length > 0 && !onBar(g.id, groups))
    .map((group) => ({ group, tabs: group.tabs.map(navTab) }))

// MoreTab opens a sheet with every group the bar has no entry for, so no page is out of reach on a phone.
export function MoreTab({ rest, active }: { rest: NavGroupView[]; active: boolean }) {
  const [open, setOpen] = useState(false)
  if (rest.length === 0) return null
  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger className={cn(tabClass, active ? 'text-primary' : 'text-text-muted')}>
        <Ellipsis size={20} />
        More
      </SheetTrigger>
      <SheetContent side="bottom" className="gap-4 overflow-y-auto p-4 pb-[max(1rem,env(safe-area-inset-bottom))]">
        <SheetTitle className="type-ui font-semibold text-text-strong">More</SheetTitle>
        {rest.map(({ group, tabs }) => (
          <section key={group.id} aria-label={group.label} className="flex flex-col gap-1">
            <h3 className="px-1 type-label text-text-muted">{group.label}</h3>
            <div className="flex flex-col overflow-hidden rounded-xl border border-border-hairline">
              {tabs.map((tab) => (
                <Link
                  key={tab.id}
                  to={tab.path}
                  onClick={() => setOpen(false)}
                  className="flex items-center gap-3 border-b border-border-hairline px-4 py-3 last:border-b-0 active:bg-surface-hover"
                >
                  <tab.icon size={16} className="text-text-muted" />
                  <span className="type-ui font-medium text-text-body">{tab.label}</span>
                </Link>
              ))}
            </div>
          </section>
        ))}
      </SheetContent>
    </Sheet>
  )
}

const tabClass = 'relative flex flex-1 flex-col items-center gap-1 py-2.5 type-meta font-medium'

function Tab({
  to,
  active,
  icon,
  label,
  dot,
}: {
  to: string
  active: boolean
  icon: React.ReactNode
  label: string
  dot?: boolean
}) {
  return (
    <Link
      to={to}
      className={cn(tabClass, active ? 'text-primary' : 'text-text-muted')}
    >
      {icon}
      {dot && <span aria-label="Needs you" className="absolute top-2 ml-5 size-2 rounded-full bg-primary" />}
      {label}
    </Link>
  )
}

const inboxTabs = (groups: NavGroup[]) => (groups.find((g) => g.id === 'inbox')?.tabs ?? []).map((id) => ({ id }))
