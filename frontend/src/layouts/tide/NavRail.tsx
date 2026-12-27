import { useId, useLayoutEffect, useRef } from 'react'
import { Link, NavLink, useLocation } from 'react-router-dom'
import { Moon, Settings, Sun } from 'lucide-react'
import { useUser } from '@/api/hooks'
import { Avatar } from '@/components/Avatar'
import { NavGroupMenu } from '@/components/NavGroupMenu'
import { TridentMark } from '@/components/TridentMark'
import { groupBadge, useNavBadges, type NavBadge } from '@/lib/navBadges'
import { useNavMenus } from '@/lib/navMenus'
import { navGroupAt, navGroups, navLocate, useDeniedNavTabs, useHiddenNavTabs, useNavLayout, type NavGroupView, type NavTabId } from '@/lib/navTabs'
import { flippedTheme, useTheme } from '@/lib/theme'
import { cn } from '@/lib/utils'
import { markNavVia } from '@/telemetry/routeSpans'
import { railEntrySlot, shellSlot } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'

// Left navigation rail shared by Tide (labelled groups + theme/settings) and Minimal (compact icon rail).
export function NavRail({ compact = false }: { compact?: boolean }) {
  const { data: user } = useUser()
  const { pathname } = useLocation()
  const badges = useNavBadges()
  const hidden = useHiddenNavTabs()
  const denied = useDeniedNavTabs()
  const layout = useNavLayout()
  const current = navLocate(pathname)
  const groups = navGroups(hidden, current, layout, denied)
  const openGroup = navGroupAt(pathname, undefined, layout)?.id
  const menus = useNavMenus()
  const idPrefix = useId()

  return (
    <nav
      aria-label="Sections"
      className={cn(
        'hidden flex-none flex-col items-center gap-1 py-3 md:flex',
        compact ? 'w-12' : 'w-[64px] border-r border-border-hairline bg-backdrop',
      )}
    >
      <Link
        to="/"
        aria-label="Poseidon home"
        className={cn(
          'relative flex items-center justify-center',
          compact ? 'mb-3 size-8 text-text-muted' : 'mb-2 size-[34px] rounded-[10px] bg-accent-live/12 text-accent-live',
        )}
      >
        <TridentMark size={compact ? 18 : 19} />
        <span className="absolute -right-1 -top-1">
          {shellSlot('BrandBadge').map(({ id, Component }) => (
            <SlotBoundary key={id} moduleId={id} slot="BrandBadge">
              <Component />
            </SlotBoundary>
          ))}
        </span>
      </Link>
      <div className="flex min-h-0 w-full flex-1 flex-col items-center gap-1 overflow-y-auto pb-2 [scrollbar-width:none]">
        {groups.map((view) => (
          <RailEntry
            key={view.group.id}
            view={view}
            open={view.group.id === openGroup}
            current={current}
            linkId={`${idPrefix}-${view.group.id}`}
            badges={badges}
            menus={menus}
            compact={compact}
          />
        ))}
      </div>
      {compact ? (
        <NavLink to="/settings" aria-label="Settings" title={user?.email ?? 'Settings'}>
          {user && <Avatar name={user.name} email={user.email} sizePx={26} />}
        </NavLink>
      ) : (
        <>
          <ThemeToggleButton />
          <NavLink
            to="/settings"
            aria-label="Settings"
            title="Settings"
            className="flex size-9 items-center justify-center rounded-lg text-text-muted hover:bg-surface-hover hover:text-text-strong"
          >
            <Settings size={17} />
          </NavLink>
          <NavLink to="/settings" aria-label="Account" title={user?.email ?? 'Account'} className="mt-1">
            {user && <Avatar name={user.name} email={user.email} sizePx={30} />}
          </NavLink>
        </>
      )}
    </nav>
  )
}

function ThemeToggleButton() {
  const { scheme, setTheme } = useTheme()
  const label = scheme === 'dark' ? 'Light theme' : 'Dark theme'
  return (
    <button
      type="button"
      onClick={() => setTheme(flippedTheme(scheme))}
      aria-label={label}
      title={label}
      className="flex size-9 items-center justify-center rounded-lg text-text-muted hover:bg-surface-hover hover:text-text-strong"
    >
      {scheme === 'dark' ? <Sun size={17} /> : <Moon size={17} />}
    </button>
  )
}

function RailEntry({
  view,
  open,
  current,
  linkId,
  badges,
  menus,
  compact,
}: {
  view: NavGroupView
  open: boolean
  current: NavTabId | undefined
  linkId: string
  badges: ReturnType<typeof useNavBadges>
  menus: ReturnType<typeof useNavMenus>
  compact: boolean
}) {
  const { group, tabs } = view
  const target = tabs[0]
  const solo = tabs.length === 1
  const asGroup = !solo || target.id === group.tabs[0]
  const label = asGroup ? group.label : target.label
  const Icon = asGroup ? group.icon : target.icon
  const hasMenu = !solo
  const badge: NavBadge = solo ? (badges.tabs[target.id] ?? {}) : groupBadge(badges, tabs)
  const menuOpen = hasMenu && menus.openId === group.id
  const menuId = `${linkId}-menu`
  const here = open && (solo ? target.id === current : true)
  const railWraps = solo ? railEntrySlot(target.id) : []

  const link = (
    <Link
      id={linkId}
      to={target.path}
      aria-label={compact ? label : undefined}
      title={compact ? (railWraps.length > 0 && (badge.count ?? 0) > 0 ? undefined : label) : undefined}
      aria-current={here ? 'page' : undefined}
      aria-expanded={hasMenu ? menuOpen : undefined}
      aria-controls={menuOpen ? menuId : undefined}
      onClick={() => {
        markNavVia('rail')
        menus.close()
      }}
      onPointerEnter={(e) => e.pointerType !== 'touch' && menus.enter(group.id, hasMenu)}
      onPointerLeave={(e) => e.pointerType !== 'touch' && menus.leave()}
      onKeyDown={(e) => {
        if (e.key === 'ArrowRight' && hasMenu) {
          e.preventDefault()
          menus.openMenu(group.id, 'keyboard')
        }
      }}
      className={
        compact
          ? cn(
              'relative flex size-9 items-center justify-center rounded-lg',
              open ? 'text-text-strong' : 'text-text-faint hover:text-text-strong',
            )
          : cn(
              'relative flex w-[58px] flex-col items-center gap-0.5 rounded-[10px] py-1.5 type-meta font-medium',
              here
                ? 'bg-surface-card text-text-strong ring-1 ring-inset ring-border-hairline [&>svg]:text-accent-live'
                : 'text-text-muted hover:bg-surface-hover hover:text-text-strong',
            )
      }
    >
      <Icon size={18} />
      {!compact && <RailLabel text={label} />}
      {compact
        ? (badge.highlight || badge.calm) &&
          (badge.count ?? 0) > 0 && (
            <span
              className={cn(
                'absolute right-1.5 top-1.5 size-1.5 rounded-full',
                badge.highlight ? 'bg-status-waiting' : 'bg-status-waiting/45',
              )}
            />
          )
        : (badge.count ?? 0) > 0 && (
            <span
              className={cn(
                'absolute right-1 top-0.5 min-w-4 rounded-full px-1 text-center text-[9.5px] font-semibold leading-4 tabular-nums',
                badge.highlight
                  ? 'rd-inbox-alert bg-status-waiting text-primary-foreground'
                  : badge.calm
                    ? 'bg-status-waiting/15 text-status-waiting ring-1 ring-inset ring-status-waiting/35'
                    : 'bg-surface-inset text-text-muted',
              )}
            >
              {badge.count}
            </span>
          )}
    </Link>
  )

  if (railWraps.length > 0) {
    return (
      <>
        {railWraps.map(({ id, Component }) => (
          <SlotBoundary key={id} moduleId={id} slot="RailEntry" fallback={link}>
            <Component compact={compact}>{link}</Component>
          </SlotBoundary>
        ))}
      </>
    )
  }

  return (
    <NavGroupMenu
      open={menuOpen}
      via={menus.via}
      contentId={menuId}
      labelledBy={linkId}
      tabs={tabs}
      badges={badges.tabs}
      side="right"
      onOpenChange={(next) => !next && menus.close()}
      onPointerEnter={menus.keep}
      onPointerLeave={menus.leave}
      onCloseFocus={() => document.getElementById(linkId)?.focus()}
    >
      {link}
    </NavGroupMenu>
  )
}

// Shrinks a word wider than the rail until it fits on up to two lines.
function RailLabel({ text }: { text: string }) {
  const ref = useRef<HTMLSpanElement>(null)
  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    const fit = () => {
      el.style.fontSize = ''
      const ratio = el.clientWidth / el.scrollWidth
      if (ratio < 1) el.style.fontSize = `${Math.max(0.6, ratio)}em`
    }
    fit()
    void document.fonts?.ready.then(fit)
  }, [text])
  return (
    <span ref={ref} className="line-clamp-2 w-full px-0.5 text-center leading-tight [overflow-wrap:normal]">
      {text}
    </span>
  )
}
