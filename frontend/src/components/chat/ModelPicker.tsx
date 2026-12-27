import { useCallback, useState, type KeyboardEvent, type ReactNode } from 'react'
import { Check, ChevronDown, Lock, Pin, Search, Star, X } from 'lucide-react'
import {
  effortOption,
  harnessAvailability,
  harnessLabel,
  modelGroupsForHarness,
  modelGroupsForProvider,
  modelOptionFor,
  providerAvailability,
  providerConfigsForHarness,
  providerForModel,
  providerLabel,
  EFFORTS,
  harnessOptions,
  type AccountAgents,
  type Availability,
  type Catalogs,
  type Effort,
  type Harness,
  type ModelGroup,
  type ModelOption,
  type Provider,
} from '@/lib/providers'
import { isFavorite, toggleFavorite, useFavorites, favoriteKey, type FavoriteConfig } from '@/lib/favorites'
import { agentCatalog, harnessEntry, modelSwitchedOff } from '@/lib/agentCatalog'
import { useAccountAgents } from '@/lib/useAccountAgents'
import { useMediaQuery } from '@/lib/useMediaQuery'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Sheet, SheetContent, SheetDescription, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { ProviderCatalogBridge } from '@/modules/HookIsolation'
import { ProviderGlyph } from '@/components/chat/ProviderGlyph'
import { cn } from '@/lib/utils'

const RAIL_MIN_WIDTH = 480
type RailTarget = Harness | 'favorites'

export function ModelPicker({
  harness,
  model,
  onSelect,
  effort,
  onEffort,
  canSwitch = false,
  pinnedModel,
  pinnedEffort,
  onPin,
  disabled,
  variant = 'chip',
  align = 'start',
  note,
  modal = false,
  className,
}: {
  harness: Harness
  model: string
  onSelect: (harness: Harness, model: string) => void
  effort?: Effort
  onEffort?: (effort: Effort) => void
  canSwitch?: boolean
  pinnedModel?: string
  pinnedEffort?: Effort
  onPin?: () => void
  disabled?: boolean
  variant?: 'chip' | 'band'
  align?: 'start' | 'end'
  note?: ReactNode
  // Inside a modal dialog the lists only scroll when the popover is modal too.
  modal?: boolean
  className?: string
}) {
  const [open, setOpen] = useState(false)
  const agents = useAccountAgents()
  const wide = useMediaQuery(`(min-width: ${RAIL_MIN_WIDTH}px)`)
  const favorites = useFavorites()
  const currentProvider = providerForModel(model)
  const modelOff = modelSwitchedOff(model)

  const lockedProvider = (h: Harness): Provider => {
    const configs = providerConfigsForHarness(h)
    return configs.some((c) => c.provider === currentProvider) ? currentProvider : (configs[0]?.provider ?? currentProvider)
  }

  // Only fetch remote provider catalogs while open and reachable by this picker.
  const providers = agentCatalog().providers
  const [catalogs, setCatalogs] = useState<Catalogs>({})
  const onCatalog = useCallback((id: string, value: unknown) => {
    setCatalogs((prev) => (Object.is(prev[id], value) ? prev : { ...prev, [id]: value }))
  }, [])
  const lockedForHarness = lockedProvider(harness)

  const [browsing, setBrowsing] = useState<RailTarget>(harness)
  const browsingOther = browsing !== harness
  const [query, setQuery] = useState('')
  const [tabs, setTabs] = useState<Partial<Record<Harness, Provider>>>({})

  const browse = (t: RailTarget) => {
    setBrowsing(t)
    setQuery('')
  }

  const selectTab = (h: Harness, p: Provider) => {
    setTabs((t) => ({ ...t, [h]: p }))
    setQuery('')
  }

  const activeTab = (h: Harness): Provider => {
    if (!canSwitch && h === harness) return lockedProvider(h)
    const stored = tabs[h]
    const configs = providerConfigsForHarness(h)
    if (stored && configs.some((c) => c.provider === stored)) return stored
    return h === harness ? lockedProvider(h) : (configs[0]?.provider ?? currentProvider)
  }

  const isPinned =
    pinnedModel !== undefined && model === pinnedModel && (pinnedEffort === undefined || effort === pinnedEffort)

  const pick = (h: Harness, value: string) => {
    setOpen(false)
    onSelect(h, value)
  }

  const openChange = (next: boolean) => {
    if (next) {
      setBrowsing(harness)
      setTabs({})
      setQuery('')
    }
    setOpen(next)
  }

  // Switched-off module harness or model on a running chat offers no switchable rows.
  const ownBlocked = canSwitch
    ? undefined
    : !harnessEntry(harness)
      ? { title: `${harnessLabel(harness)} can't start on this account.`, fix: harnessAvailability(harness, agents).fix }
      : modelOff
        ? { title: "This chat's model can't be changed here.", fix: 'Its backend is switched off on this deployment.' }
        : undefined

  const harnessEnabled = (h: Harness) => h === harness || (canSwitch && harnessAvailability(h, agents).ok)
  const railDetail = (h: Harness) =>
    h !== harness && !canSwitch ? 'start a new chat to switch agent' : harnessAvailability(h, agents).detail

  const allGroupsFor = (h: Harness) => {
    if (ownBlocked) return []
    const all = modelGroupsForHarness(h, catalogs)
    if (canSwitch) return all
    const locked = all.filter((g) => g.provider === currentProvider)
    return locked.length ? locked : all
  }

  const filterGroups = (groups: ModelGroup[]) =>
    groups
      .map((g) => ({ ...g, models: g.models.filter((m) => matchesModel(m, g.label, query)) }))
      .filter((g) => g.models.length > 0)

  const shownGroups = (h: Harness) => filterGroups(allGroupsFor(h))
  const shownTabGroups = (h: Harness) => filterGroups(modelGroupsForProvider(h, activeTab(h), catalogs))

  const commitFirstMatch = (h: Harness, groups: ModelGroup[]) => {
    const group = groups.find((g) => providerAvailability(g.provider, agents).ok)
    if (group) pick(h, group.models[0].value)
  }

  const favoriteEnabled = (f: FavoriteConfig): { ok: boolean; reason?: string } => {
    if (!canSwitch && (ownBlocked || f.harness !== harness || providerForModel(f.model) !== currentProvider)) {
      return { ok: false, reason: 'start a new chat to switch' }
    }
    const hAvail = harnessAvailability(f.harness, agents)
    if (!(f.harness === harness || hAvail.ok)) return { ok: false, reason: hAvail.fix }
    const pAvail = providerAvailability(providerForModel(f.model), agents)
    if (!pAvail.ok) return { ok: false, reason: pAvail.fix }
    return { ok: true }
  }

  const shownFavorites = favorites.filter((f) => matchesFavorite(f, query, catalogs))

  const commitFirstFavorite = () => {
    const first = shownFavorites.find((f) => favoriteEnabled(f).ok)
    if (first) pick(first.harness, first.model)
  }

  const narrowHarnesses = ownBlocked
    ? []
    : harnessOptions().filter((p) => harnessEnabled(p.value) && (!query || shownGroups(p.value).length > 0))

  const sheetHarness = browsing === 'favorites' ? harness : browsing
  const sheetBrowses = canSwitch && !query

  const current = modelOptionFor(harness, model, catalogs)
  const effortPick = effort ? effortOption(effort) : undefined

  const renderFavorites = (bare?: boolean) => (
    <FavoriteRows
      favorites={shownFavorites}
      catalogs={catalogs}
      harness={harness}
      model={model}
      enabledFor={favoriteEnabled}
      query={query}
      onPick={pick}
      bare={bare}
    />
  )

  const triggerProps = {
    disabled,
    'aria-label': 'Model',
    className: cn(
      'rounded-lg text-left transition-colors disabled:opacity-50',
      variant === 'band'
        ? 'flex flex-none items-center gap-2.5 px-1 py-0.5 hover:bg-surface-hover'
        : 'inline-flex min-w-0 items-center gap-2 px-2 py-1.5 type-ui font-medium text-text-strong hover:bg-surface-hover',
      className,
    ),
  }
  const triggerFace = (
    <>
      <ProviderGlyph provider={harness} size={variant === 'band' ? 20 : 16} className="flex-none" />
      {variant === 'band' ? (
        <span className="min-w-0">
          <span className="flex items-center gap-1 type-ui font-semibold text-text-strong">
            <span className="truncate">{current.short}</span>
            <ChevronDown size={13} className="flex-none text-text-faint" />
          </span>
          <span className="block truncate type-meta text-text-faint">
            {isPinned ? 'your default · ' : ''}
            {harnessLabel(harness)}
            {modelOff ? '' : ` · ${providerLabel(currentProvider)}`}
            {effortPick ? ` · ${effortPick.label.toLowerCase()} effort` : ''}
          </span>
        </span>
      ) : (
        <>
          <span className="truncate">{current.short}</span>
          {effortPick && <span className="whitespace-nowrap type-meta font-normal text-text-faint max-sm:hidden">{effortPick.label.toLowerCase()}</span>}
          {isPinned && <span className="type-meta font-normal text-text-faint max-sm:hidden">default</span>}
          <ChevronDown size={13} className="flex-none text-text-faint" />
        </>
      )}
    </>
  )
  const chrome = (
    <>
      {onEffort && <EffortStrip effort={effort ?? ''} onSelect={onEffort} touch={!wide} />}

      <div className="flex flex-none items-center gap-3 border-t border-border-hairline bg-surface-inset/55 px-3 py-2 type-meta text-text-faint">
        {onPin && !browsingOther && (
          <button
            type="button"
            onClick={onPin}
            disabled={isPinned}
            className="inline-flex items-center gap-1.5 rounded-md px-1 py-0.5 hover:text-text-body disabled:cursor-default disabled:hover:text-text-faint"
          >
            <Pin size={12} />
            {isPinned ? 'Default for new chats' : 'Pin as default for new chats'}
          </button>
        )}
        <div className="flex-1" />
        <span className="text-right">
          {browsing === 'favorites'
            ? 'a favorite is the whole configuration — agent and model'
            : browsingOther
              ? `pick a model to switch to ${harnessLabel(browsing as Harness)}`
              : (note ?? '★ a row to shortlist that configuration')}
        </span>
      </div>
    </>
  )

  return (
    <>
      <ProviderCatalogBridge
        providers={providers}
        open={open}
        canSwitch={canSwitch}
        lockedProvider={lockedForHarness}
        onCatalog={onCatalog}
      />
      {wide ? (
        <Popover modal={modal} open={open} onOpenChange={openChange}>
          <PopoverTrigger {...triggerProps}>{triggerFace}</PopoverTrigger>
          <PopoverContent
            align={align}
            collisionPadding={12}
            className="flex max-h-(--radix-popover-content-available-height) w-[540px] flex-col overflow-hidden p-0"
          >
              <div className="flex min-h-0">
                <div className="flex max-h-[360px] w-[194px] flex-none flex-col overflow-y-auto border-r border-border-hairline bg-surface-inset/45 p-1.5">
                  <RailRow
                    active={browsing === 'favorites'}
                    icon={<Star size={18} className="mt-0.5 flex-none fill-status-review/90 text-status-review" />}
                    label="Favorites"
                    detail="your shortlisted configs"
                    onClick={() => browse('favorites')}
                    badge={
                      favorites.length > 0 && (
                        <span className="absolute right-2 top-2.5 rounded-full bg-surface-active px-1.5 type-meta font-semibold text-primary">
                          {favorites.length}
                        </span>
                      )
                    }
                  />
                  <div className="px-2 pb-1 pt-2 type-label text-text-faint">Agent</div>
                  {harnessOptions().map((p) => {
                    const avail = harnessAvailability(p.value, agents)
                    const enabled = harnessEnabled(p.value)
                    return (
                      <RailRow
                        key={p.value}
                        active={p.value === browsing}
                        disabled={!enabled}
                        title={!enabled ? (avail.fix ?? railDetail(p.value)) : undefined}
                        icon={<ProviderGlyph provider={p.value} size={20} className="mt-0.5" />}
                        label={p.label}
                        detail={railDetail(p.value)}
                        detailWarn={!avail.ok}
                        onClick={() => browse(p.value)}
                        badge={
                          p.value === harness ? (
                            <Check size={13} className="absolute right-2 top-2.5 text-primary" />
                          ) : !avail.ok ? (
                            <Lock size={11} className="absolute right-2 top-3 text-text-faint" />
                          ) : null
                        }
                      />
                    )
                  })}
                </div>
                <div className="flex min-w-0 flex-1 flex-col">
                  {browsing === 'favorites' ? (
                    <>
                      <ModelSearch
                        query={query}
                        onQuery={setQuery}
                        label="Search favorites"
                        placeholder="Search favorites…"
                        onCommit={commitFirstFavorite}
                      />
                      {renderFavorites()}
                    </>
                  ) : ownBlocked ? (
                    <BlockedPanel title={ownBlocked.title} fix={ownBlocked.fix} />
                  ) : (
                    <>
                      <ProviderTabs
                        harness={browsing}
                        active={activeTab(browsing)}
                        agents={agents}
                        locked={!canSwitch}
                        lockedProvider={lockedProvider(browsing)}
                        onSelect={(p) => selectTab(browsing, p)}
                      />
                      <ModelSearch
                        query={query}
                        onQuery={setQuery}
                        label={`Search ${harnessLabel(browsing)} models`}
                        placeholder="Search models…"
                        onCommit={() => commitFirstMatch(browsing, shownTabGroups(browsing))}
                      />
                      <ModelPane
                        harness={browsing}
                        provider={activeTab(browsing)}
                        groups={shownTabGroups(browsing)}
                        agents={agents}
                        model={model}
                        pinnedModel={pinnedModel}
                        browsingOther={browsingOther}
                        query={query}
                        favorites={favorites}
                        onPick={(value) => pick(browsing, value)}
                      />
                    </>
                  )}
                </div>
              </div>
            {chrome}
          </PopoverContent>
        </Popover>
      ) : (
        <Sheet open={open} onOpenChange={openChange}>
          <SheetTrigger {...triggerProps}>{triggerFace}</SheetTrigger>
          <SheetContent
            side="bottom"
            showCloseButton={false}
            // Focusing the search raises the soft keyboard over the sheet the moment it opens.
            onOpenAutoFocus={(e) => e.preventDefault()}
            className="h-[85dvh] overflow-hidden pb-[env(safe-area-inset-bottom)]"
          >
            <SheetTitle className="sr-only">Model</SheetTitle>
            <SheetDescription className="sr-only">Pick the agent, model and effort</SheetDescription>
            <div className="mx-auto mb-1 mt-2 h-1 w-10 flex-none rounded-full bg-border-hairline" />
            <ModelSearch
              query={query}
              onQuery={setQuery}
              label="Search agents and models"
              placeholder="Search models…"
              onCommit={() =>
                shownFavorites.some((f) => favoriteEnabled(f).ok)
                  ? commitFirstFavorite()
                  : commitFirstMatch(harness, shownGroups(harness))
              }
            />
            {sheetBrowses && harnessOptions().length > 1 && (
              <AgentPills
                browsing={sheetHarness}
                current={harness}
                enabled={harnessEnabled}
                onBrowse={browse}
              />
            )}
            <div className="min-h-0 flex-1 overflow-y-auto py-1.5">
              {shownFavorites.length > 0 && (
                <div>
                  <div className="flex items-center gap-2 px-3 pb-1 pt-2 type-label text-text-faint">
                    <Star size={11} className="fill-status-review/90 text-status-review" />
                    Favorites
                  </div>
                  {renderFavorites(true)}
                </div>
              )}
              {sheetBrowses && (
                <>
                  <ProviderTabs
                    harness={sheetHarness}
                    active={activeTab(sheetHarness)}
                    agents={agents}
                    locked={false}
                    lockedProvider={lockedProvider(sheetHarness)}
                    onSelect={(p) => selectTab(sheetHarness, p)}
                  />
                  <ModelPane
                    harness={sheetHarness}
                    provider={activeTab(sheetHarness)}
                    groups={shownTabGroups(sheetHarness)}
                    agents={agents}
                    model={sheetHarness === harness ? model : undefined}
                    pinnedModel={pinnedModel}
                    browsingOther={sheetHarness !== harness}
                    query={query}
                    favorites={favorites}
                    onPick={(value) => pick(sheetHarness, value)}
                    bare
                  />
                </>
              )}
              {!sheetBrowses && narrowHarnesses.map((p) => (
                <div key={p.value}>
                  <div className="flex items-center gap-2 px-3 pb-1 pt-2 type-label text-text-faint">
                    <ProviderGlyph provider={p.value} size={12} />
                    {p.label}
                  </div>
                  <ModelPane
                    harness={p.value}
                    groups={shownGroups(p.value)}
                    agents={agents}
                    model={p.value === harness ? model : undefined}
                    pinnedModel={pinnedModel}
                    browsingOther={p.value !== harness}
                    query={query}
                    favorites={favorites}
                    onPick={(value) => pick(p.value, value)}
                    bare
                  />
                </div>
              ))}
              {ownBlocked ? (
                <BlockedPanel title={ownBlocked.title} fix={ownBlocked.fix} />
              ) : (
                !sheetBrowses && narrowHarnesses.length === 0 && shownFavorites.length === 0 && <NoMatch query={query} />
              )}
              <LockedSummary agents={agents} harness={harness} canSwitch={canSwitch} />
            </div>
            {chrome}
          </SheetContent>
        </Sheet>
      )}
    </>
  )
}

function RailRow({
  active,
  disabled,
  title,
  icon,
  label,
  detail,
  detailWarn,
  badge,
  onClick,
}: {
  active: boolean
  disabled?: boolean
  title?: string
  icon: ReactNode
  label: string
  detail?: string
  detailWarn?: boolean
  badge?: ReactNode
  onClick: () => void
}) {
  return (
    <button
      type="button"
      disabled={disabled}
      title={title}
      onClick={onClick}
      className={cn(
        'relative flex w-full items-start gap-2 rounded-lg px-2.5 py-2 pr-6 text-left disabled:cursor-not-allowed disabled:opacity-55',
        active ? 'bg-surface-panel shadow-sm' : 'enabled:hover:bg-surface-hover',
      )}
    >
      {icon}
      <span className="min-w-0">
        <span className="block truncate type-ui font-semibold text-text-strong">{label}</span>
        {detail && <span className={cn('block type-meta', detailWarn ? 'text-status-pending' : 'text-text-faint')}>{detail}</span>}
      </span>
      {badge}
    </button>
  )
}

function AgentPills({
  browsing,
  current,
  enabled,
  onBrowse,
}: {
  browsing: Harness
  current: Harness
  enabled: (h: Harness) => boolean
  onBrowse: (h: Harness) => void
}) {
  return (
    <div role="group" aria-label="Agent" className="flex flex-none gap-1.5 overflow-x-auto border-b border-border-hairline px-3 py-2">
      {harnessOptions().map((p) => (
        <button
          key={p.value}
          type="button"
          disabled={!enabled(p.value)}
          aria-pressed={p.value === browsing}
          onClick={() => onBrowse(p.value)}
          className={cn(
            'inline-flex min-h-9 flex-none items-center gap-1.5 whitespace-nowrap rounded-full border px-3 type-ui font-semibold disabled:opacity-45',
            p.value === browsing
              ? 'border-primary/40 bg-surface-active text-primary'
              : 'border-border-hairline text-text-body',
          )}
        >
          <ProviderGlyph provider={p.value} size={14} />
          {p.label}
          {p.value === current ? <Check size={12} /> : !enabled(p.value) && <Lock size={11} className="text-text-faint" />}
        </button>
      ))}
    </div>
  )
}

function PickRow({
  leading,
  label,
  subtitle,
  badge,
  selected,
  pickDisabled,
  pickTitle,
  starred,
  starDisabled,
  touch,
  onPick,
  onStar,
}: {
  leading?: ReactNode
  label: string
  subtitle?: string
  badge?: ReactNode
  selected: boolean
  pickDisabled?: boolean
  pickTitle?: string
  starred: boolean
  starDisabled?: boolean
  // A touch row has no hover: its star always shows, and both targets are finger-sized.
  touch?: boolean
  onPick: () => void
  onStar: () => void
}) {
  return (
    <div className={cn('group flex items-center', selected ? 'bg-surface-active' : 'hover:bg-surface-hover', pickDisabled && 'opacity-45')}>
      <button
        type="button"
        onClick={onPick}
        disabled={pickDisabled}
        title={pickTitle}
        className={cn(
          'flex min-w-0 flex-1 items-center gap-2.5 py-2 pl-3 text-left disabled:cursor-not-allowed',
          touch && 'min-h-11',
        )}
      >
        {leading}
        <span className="min-w-0">
          <span className="block truncate type-ui font-medium text-text-strong">{label}</span>
          {subtitle && <span className="block truncate type-meta text-text-faint">{subtitle}</span>}
        </span>
        <span className="flex-1" />
        {badge}
        {selected && <Check size={13} className="flex-none text-primary" />}
      </button>
      <button
        type="button"
        onClick={onStar}
        disabled={starDisabled}
        aria-label={starred ? 'Remove from favorites' : 'Add to favorites'}
        title={starred ? 'Remove from favorites' : 'Add to favorites'}
        className={cn(
          'flex-none rounded-md focus-visible:opacity-100 disabled:cursor-not-allowed',
          touch ? 'flex size-11 items-center justify-center' : 'mx-1.5 p-1.5',
          starred
            ? 'text-status-review hover:bg-surface-hover'
            : cn('text-text-faint hover:text-status-review', !touch && 'opacity-0 group-hover:opacity-100'),
        )}
      >
        <Star size={touch ? 16 : 13} className={cn(starred && 'fill-current')} />
      </button>
    </div>
  )
}

function EffortStrip({ effort, onSelect, touch }: { effort: Effort; onSelect: (effort: Effort) => void; touch?: boolean }) {
  return (
    <div className="flex flex-none flex-col gap-1.5 border-t border-border-hairline bg-surface-inset/45 px-3 py-2">
      <div className="flex items-baseline gap-2">
        <span className="flex-none type-label text-text-faint">Effort</span>
        <span className="truncate type-meta text-text-faint">{effortOption(effort).blurb ?? 'how hard it thinks per turn'}</span>
      </div>
      <div className={cn('flex gap-1', touch ? 'overflow-x-auto' : 'flex-wrap')} role="group" aria-label="Reasoning effort">
        {EFFORTS.map((e) => (
          <button
            key={e.value || 'default'}
            type="button"
            aria-pressed={e.value === effort}
            onClick={() => onSelect(e.value)}
            className={cn(
              'rounded-md type-ui font-semibold',
              touch ? 'flex-none whitespace-nowrap px-3 py-2' : 'px-2 py-0.5',
              e.value === effort ? 'bg-surface-active text-primary' : 'text-text-muted hover:bg-surface-hover hover:text-text-strong',
            )}
          >
            {e.label}
          </button>
        ))}
      </div>
    </div>
  )
}

function ProviderTabs({
  harness,
  active,
  agents,
  locked,
  lockedProvider,
  onSelect,
}: {
  harness: Harness
  active: Provider
  agents: AccountAgents
  locked: boolean
  lockedProvider: Provider
  onSelect: (p: Provider) => void
}) {
  const configs = providerConfigsForHarness(harness)
  return (
    <div className="@container flex flex-none gap-1 overflow-x-auto border-b border-border-hairline px-2 pt-1.5">
      {configs.map((c) => {
        const avail = providerAvailability(c.provider, agents)
        const disabled = locked && c.provider !== lockedProvider
        return (
          <button
            key={c.provider}
            type="button"
            disabled={disabled}
            title={disabled ? 'start a new chat to switch backend' : undefined}
            onClick={() => onSelect(c.provider)}
            className={cn(
              '-mb-px flex items-center gap-1.5 whitespace-nowrap rounded-t-md border-b-2 px-2.5 pb-2 pt-1.5 type-ui font-semibold disabled:cursor-not-allowed disabled:opacity-45',
              c.provider === active
                ? 'border-primary text-text-strong'
                : 'border-transparent text-text-muted enabled:hover:bg-surface-hover enabled:hover:text-text-strong',
            )}
          >
            {c.label}
            <span className="hidden type-meta font-normal text-text-faint @[420px]:inline">{c.tag}</span>
            {!avail.ok && <Lock size={10} className="text-text-faint" />}
          </button>
        )
      })}
    </div>
  )
}

function ModelPane({
  harness,
  provider,
  groups,
  agents,
  model,
  pinnedModel,
  browsingOther,
  query,
  favorites,
  onPick,
  bare,
}: {
  harness: Harness
  provider?: Provider
  groups: ModelGroup[]
  agents: AccountAgents
  model?: string
  pinnedModel?: string
  browsingOther: boolean
  query: string
  favorites: FavoriteConfig[]
  onPick: (value: string) => void
  bare?: boolean
}) {
  const avail = harnessAvailability(harness, agents)
  if (!avail.ok) return <BlockedPanel title={`${harnessLabel(harness)} can't start on this account.`} fix={avail.fix} />
  if (provider) {
    const pAvail = providerAvailability(provider, agents)
    if (!pAvail.ok) return <BlockedPanel title={`${providerLabel(provider)} models can't launch on this account.`} fix={pAvail.fix} />
  }

  return (
    <div className={bare ? undefined : 'max-h-[286px] min-h-0 flex-1 overflow-y-auto py-1.5'}>
      {groups.length === 0 ? (
        <NoMatch query={query} />
      ) : (
        groups.map((g) => (
          <ModelGroupRows
            // Provider alone isn't unique (OpenRouter stacks popular + full catalog).
            key={`${g.provider}-${g.label}`}
            label={g.label}
            hideLabel={bare && groups.length === 1}
            provider={g.provider}
            models={g.models}
            availability={providerAvailability(g.provider, agents)}
            harness={harness}
            model={model}
            pinnedModel={pinnedModel}
            browsingOther={browsingOther}
            favorites={favorites}
            onPick={onPick}
            touch={bare}
          />
        ))
      )}
    </div>
  )
}

function BlockedPanel({ title, fix }: { title: string; fix?: string }) {
  return (
    <div className="m-2 flex gap-2.5 rounded-lg border border-status-pending/35 bg-status-pending/10 p-3">
      <Lock size={14} className="mt-px flex-none text-status-pending" />
      <p className="type-meta text-text-body">
        <span className="font-semibold text-text-strong">{title}</span> {fix}
      </p>
    </div>
  )
}

function FavoriteRows({
  favorites,
  catalogs,
  harness,
  model,
  enabledFor,
  query,
  onPick,
  bare,
}: {
  favorites: FavoriteConfig[]
  catalogs?: Catalogs
  harness: Harness
  model: string
  enabledFor: (f: FavoriteConfig) => { ok: boolean; reason?: string }
  query: string
  onPick: (harness: Harness, model: string) => void
  bare?: boolean
}) {
  const rows =
    favorites.length === 0 ? (
      <p className="px-4 py-6 text-center type-body text-text-faint">
        {query ? `No favorite matches “${query}”.` : 'Nothing shortlisted yet — ★ any model row to keep its configuration here.'}
      </p>
    ) : (
      favorites.map((f) => {
        const opt = modelOptionFor(f.harness, f.model, catalogs)
        const enabled = enabledFor(f)
        return (
          <PickRow
            key={favoriteKey(f)}
            leading={<ProviderGlyph provider={f.harness} size={18} />}
            label={opt.short}
            subtitle={`${harnessLabel(f.harness)} · ${providerLabel(providerForModel(f.model))}`}
            selected={f.harness === harness && f.model === model}
            pickDisabled={!enabled.ok}
            pickTitle={!enabled.ok ? enabled.reason : undefined}
            starred
            onPick={() => onPick(f.harness, f.model)}
            onStar={() => toggleFavorite(f)}
            touch={bare}
          />
        )
      })
    )
  if (bare) return <>{rows}</>
  return <div className="max-h-[318px] min-h-0 flex-1 overflow-y-auto py-1.5">{rows}</div>
}

function ModelSearch({
  query,
  onQuery,
  label,
  placeholder,
  onCommit,
}: {
  query: string
  onQuery: (q: string) => void
  label: string
  placeholder: string
  onCommit: () => void
}) {
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key !== 'Enter') return
    e.preventDefault()
    onCommit()
  }
  return (
    <div className="flex flex-none items-center gap-2 border-b border-border-hairline px-3 py-2">
      <Search size={13} className="flex-none text-text-faint" />
      <input
        type="text"
        value={query}
        onChange={(e) => onQuery(e.target.value)}
        onKeyDown={onKeyDown}
        placeholder={placeholder}
        aria-label={label}
        className="min-w-0 flex-1 bg-transparent type-body text-text-strong placeholder:text-text-faint focus:outline-none"
      />
      {query && (
        <button
          type="button"
          onClick={() => onQuery('')}
          aria-label="Clear search"
          className="flex-none rounded p-0.5 text-text-faint hover:text-text-body"
        >
          <X size={13} />
        </button>
      )}
    </div>
  )
}

function NoMatch({ query }: { query: string }) {
  return <p className="px-3 py-6 text-center type-body text-text-faint">No model matches &ldquo;{query}&rdquo;.</p>
}

function matchesModel(m: ModelOption, groupLabel: string, query: string): boolean {
  const q = query.trim().toLowerCase()
  if (!q) return true
  return `${m.short} ${m.label} ${m.value} ${groupLabel}`.toLowerCase().includes(q)
}

function matchesFavorite(f: FavoriteConfig, query: string, catalogs?: Catalogs): boolean {
  const q = query.trim().toLowerCase()
  if (!q) return true
  const opt = modelOptionFor(f.harness, f.model, catalogs)
  return `${opt.short} ${opt.label} ${f.model} ${harnessLabel(f.harness)} ${providerLabel(providerForModel(f.model))}`
    .toLowerCase()
    .includes(q)
}

function ModelGroupRows({
  label,
  hideLabel,
  provider,
  models,
  availability,
  harness,
  model,
  pinnedModel,
  browsingOther,
  favorites,
  onPick,
  touch,
}: {
  label: string
  hideLabel?: boolean
  provider: Provider
  models: ModelOption[]
  availability: Availability
  harness: Harness
  model?: string
  pinnedModel?: string
  browsingOther: boolean
  favorites: FavoriteConfig[]
  onPick: (value: string) => void
  touch?: boolean
}) {
  return (
    <>
      {!(hideLabel && availability.ok) && (
        <div className="flex items-center gap-2 px-3 pb-0.5 pt-2 type-label text-text-faint">
          <ProviderGlyph provider={provider} size={11} />
          {label}
          {!availability.ok && (
            <span className="ml-auto type-meta font-normal normal-case tracking-normal text-status-pending">
              {availability.detail}
            </span>
          )}
        </div>
      )}
      {models.map((m) => (
        <PickRow
          key={m.value || 'default'}
          label={m.short}
          subtitle={m.blurb}
          badge={
            !browsingOther && pinnedModel !== undefined && m.value === pinnedModel ? (
              <span className="rounded-full border border-primary/40 px-1.5 py-px type-label text-primary">default</span>
            ) : null
          }
          selected={!browsingOther && m.value === model}
          pickDisabled={!availability.ok}
          starred={isFavorite(favorites, { harness, model: m.value })}
          starDisabled={!availability.ok}
          onStar={() => toggleFavorite({ harness, model: m.value })}
          onPick={() => onPick(m.value)}
          touch={touch}
        />
      ))}
    </>
  )
}

function LockedSummary({ agents, harness, canSwitch }: { agents: AccountAgents; harness: Harness; canSwitch: boolean }) {
  if (!canSwitch) return null
  const locked = harnessOptions().filter((p) => p.value !== harness && !harnessAvailability(p.value, agents).ok)
  if (!locked.length) return null
  return (
    <div className="mt-1 border-t border-border-hairline px-3 pb-1 pt-2">
      {locked.map((p) => (
        <p key={p.value} className="flex items-start gap-2 py-1 type-meta text-text-faint">
          <Lock size={11} className="mt-0.5 flex-none" />
          <span>
            <span className="font-semibold text-text-muted">{p.label}</span> — {harnessAvailability(p.value, agents).fix}
          </span>
        </p>
      ))}
    </div>
  )
}
