import { type ReactNode, useCallback, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Puzzle } from 'lucide-react'
import { Navigate, NavLink, useParams, useSearchParams } from 'react-router-dom'
import { useModuleSettings, usePacks, useSecrets } from '@/api/hooks'
import { LAYER_ICON, LayerPage } from '@/components/LayerPage'
import { ModuleSettingsPage } from '@/components/ModuleSettingsPage'
import { PageTabs } from '@/components/PageTabs'
import { ProfileHeader, ProfileRow, SESSIONS } from '@/components/SessionProfile'
import { agentCatalog } from '@/lib/agentCatalog'
import { layoutLabel, useDrawnLayouts } from '@/lib/layout'
import { type Layer, toLayers } from '@/lib/layers'
import { takes, useProfileLens, useWithProfile } from '@/lib/profileLens'
import { cn } from '@/lib/utils'
import { useIsMobile } from '@/lib/useMediaQuery'
import { SettingsVisibilityBridge } from '@/modules/HookIsolation'
import type { SettingsBlock } from '@/modules/types'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { usePermittedSettings, type SettingsSection } from '@/pages/settingsSections'

function railLink(active: boolean) {
  return cn(
    'flex flex-none items-center gap-2 whitespace-nowrap rounded-lg px-3 py-2 type-ui font-medium transition-colors',
    active ? 'bg-surface-active text-primary' : 'text-text-muted hover:bg-surface-hover hover:text-text-strong',
  )
}

function connectCallback(params: URLSearchParams): boolean {
  return agentCatalog().credentials.some((s) => s.callbackParam && params.has(s.callbackParam))
}

// A rail of sections, each holding core's blocks plus the modules' (pages/settingsSections), one page per layer a
// session stacks, and one per module whose settings the reader may change (/settings/modules/<id>, a level below the
// sections so no section's slug can take it). The profile row above the layers says whose sessions they are seen as.
export function SettingsPage({ sections: given }: { sections?: SettingsSection[] }) {
  const permitted = usePermittedSettings()
  const sections = given ?? permitted
  const { section = '', module: moduleId } = useParams()
  const [params] = useSearchParams()
  const allBlocks = useMemo(() => sections.flatMap((s) => s.blocks), [sections])
  const [visibility, setVisibility] = useState<Record<string, boolean>>({})
  const onVisible = useCallback((id: string, visible: boolean) => {
    setVisibility((prev) => (prev[id] === visible ? prev : { ...prev, [id]: visible }))
  }, [])
  const drawn = useDrawnLayouts()
  const packs = usePacks()
  const profile = useProfileLens()
  const href = useWithProfile()
  const layers = toLayers(packs.data?.packs ?? [])
  const body = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (body.current) body.current.scrollTop = 0
  }, [section, moduleId])
  const modules = useModuleSettings()
  const managed = modules.data ?? []
  const module = managed.find((m) => m.id === moduleId)
  const active = sections.find((s) => s.slug === section)
  const layer = layers.find((l) => l.slug === section)
  if (moduleId) {
    // What an earlier visit cached may since be gone, so the first read of this one decides.
    if (modules.isPending || (modules.isFetching && !modules.isFetchedAfterMount)) return null
    if (!module && !modules.error) return <Navigate to={href(`/settings/${sections[0].slug}`)} replace />
  } else if (!active && !layer) {
    const callback = !section && connectCallback(params)
    if ((packs.isLoading || packs.isFetching) && !callback) return null
    const to = callback ? 'api-keys' : sections[0].slug
    const query = params.toString()
    return <Navigate to={`/settings/${to}${query ? `?${query}` : ''}`} replace />
  }
  const shown = (active?.blocks ?? []).filter((b) => (!b.useVisible || visibility[b.id] === true) && (!b.layout || drawn.includes(b.layout)))
  const picker = shown.some((b) => b.id === 'layouts')
  const options = picker ? shown.filter((b) => b.layout) : []
  const blocks = shown.filter((b) => !options.includes(b))
  const rail = sections.filter((s) => !s.layer)
  // Beside the first Admin entry: groups are drawn in the order they first appear.
  const entries: Omit<SettingsSection, 'blocks'>[] = [...rail]
  entries.splice(rail.findIndex((s) => s.group === 'Admin') + 1, 0,
    ...managed.map((m) => ({ slug: `modules/${m.id}`, label: m.title, icon: Puzzle, group: 'Modules' })))
  const groups = [...new Set(entries.map((s) => s.group))]

  return (
    <div className="flex h-full flex-col">
      <SettingsVisibilityBridge blocks={allBlocks} onVisible={onVisible} />
      <header className="flex h-14 flex-none items-center gap-3 border-b border-border-hairline px-6">
        <h1 className="type-title text-text-strong">Settings</h1>
      </header>
      <div ref={body} className="scroll min-h-0 flex-1 overflow-y-auto [container-type:size]">
        <div className="mx-auto flex max-w-[840px] flex-col gap-6 px-6 py-6 md:flex-row md:gap-10">
          <Rail shows={[section, moduleId, entries.length, layers.length, profile?.name].join()}>
            {groups.map((group) => (
              <div key={group ?? 'more'} className="flex flex-none gap-1 md:flex-col md:gap-0.5">
                {group && <div className="hidden px-3 pb-1 type-label uppercase text-text-muted md:block">{group}</div>}
                {entries
                  .filter((s) => s.group === group)
                  .map(({ slug, label, icon: Icon }) =>
                    slug === SESSIONS ? (
                      <div key={slug} className="flex flex-none gap-1 md:flex-col md:gap-0.5">
                        <ProfileRow railLink={railLink} />
                        {layers.map((l) => (
                          <LayerLink key={l.slug} layer={l} to={href(`/settings/${l.slug}`)} />
                        ))}
                      </div>
                    ) : (
                      <NavLink key={slug} end to={href(`/settings/${slug}`)} className={({ isActive }) => railLink(isActive)}>
                        <Icon size={16} />
                        {label}
                      </NavLink>
                    ),
                  )}
              </div>
            ))}
          </Rail>

          <div className="min-w-0 flex-1 pb-6 md:max-w-[580px]">
            {module && (
              <SlotBoundary key={module.id} moduleId={module.id} slot="SettingsPanel">
                <ModuleSettingsPage module={module} />
              </SlotBoundary>
            )}
            {moduleId && !module && (
              <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">Could not load this module's settings.</p>
            )}
            {layer && <LayerPage layer={layer} layers={layers} profile={profile} profileHref={href(`/settings/${SESSIONS}`)} blocks={blocks} />}
            {section === SESSIONS && <ProfileHeader profile={profile} />}
            {section === SESSIONS && !profile && (
              <PageTabs
                parts={blocks.map((b) => ({
                  id: b.id,
                  title: b.title,
                  blurb: b.blurb,
                  body: (
                    <SlotBoundary moduleId={b.id} slot="SettingsPanel">
                      <b.Panel />
                    </SlotBoundary>
                  ),
                }))}
                label="Default"
              />
            )}
            {section !== SESSIONS && !layer &&
              blocks.map((block, i) => (
                <section key={block.id} className={cn((i > 0 || layer) && 'mt-8')}>
                  <h2 className="mb-1 type-heading text-text-strong">{block.title}</h2>
                  <p className="mb-4 type-body text-text-muted">{block.blurb}</p>
                  <SlotBoundary moduleId={block.id} slot="SettingsPanel">
                    <block.Panel />
                  </SlotBoundary>
                  {block.id === 'layouts' && options.length > 0 && <LayoutOptions blocks={options} drawn={drawn} />}
                </section>
              ))}
          </div>
        </div>
      </div>
    </div>
  )
}

// The rail scrolls by itself, sideways on a phone and down on a short desktop, so the open entry is brought into view
// whenever the width or shows (the page and the entries) changes. scrollIntoView would move the page under it too.
function Rail({ shows, children }: { shows: string; children: ReactNode }) {
  const ref = useRef<HTMLElement>(null)
  const phone = useIsMobile()
  useLayoutEffect(() => {
    const rail = ref.current
    const open = rail?.querySelector('[aria-current="page"]')?.getBoundingClientRect()
    if (!rail || !open) return
    const view = rail.getBoundingClientRect()
    rail.scrollLeft += open.left + open.width / 2 - (view.left + view.width / 2)
    if (open.top < view.top || open.bottom > view.bottom) rail.scrollTop += open.top - view.top - view.height / 2
  }, [shows, phone])
  return (
    <nav
      ref={ref}
      aria-label="Settings sections"
      className="scroll -mx-6 flex flex-none gap-1 overflow-x-auto px-6 md:sticky md:top-0 md:mx-0 md:max-h-[calc(100cqh-3rem)] md:w-[200px] md:flex-col md:gap-4 md:self-start md:overflow-x-hidden md:overflow-y-auto md:px-0"
    >
      {children}
    </nav>
  )
}

// A layer on the rail; seen through a profile it counts what that profile takes from it.
function LayerLink({ layer, to }: { layer: Layer; to: string }) {
  const profile = useProfileLens()
  const secrets = useSecrets().data?.secrets ?? []
  const Icon = LAYER_ICON[layer.kind]
  let tail: string | undefined
  if (profile) {
    const t = takes(layer, profile, secrets)
    const n = [...t.skills, ...t.secrets].filter((r) => r.take === 'gets').length
    tail = n ? `takes ${n}` : '—'
  }
  return (
    <NavLink to={to} className={({ isActive }) => railLink(isActive)}>
      <Icon size={16} />
      <span className="min-w-0 truncate">{layer.label}</span>
      {tail && <span className={cn('ml-auto pl-2 type-meta', tail.startsWith('takes') ? 'text-primary' : 'text-text-muted')}>{tail}</span>}
    </NavLink>
  )
}

// The drawn layouts' own blocks, in one box under the picker so they read as part of the choice.
function LayoutOptions({ blocks, drawn }: { blocks: SettingsBlock[]; drawn: string[] }) {
  return (
    <div className="mt-4 rounded-xl border border-border-hairline bg-surface-inset/40 p-4">
      <h3 className="mb-4 type-label uppercase text-text-muted">Options for {drawn.map(layoutLabel).join(' · ')}</h3>
      {blocks.map((block, i) => (
        <section key={block.id} className={cn(i > 0 && 'mt-6')}>
          <h4 className="mb-1 type-heading text-text-strong">{block.title}</h4>
          <p className="mb-3 type-body text-text-muted">{block.blurb}</p>
          <SlotBoundary moduleId={block.id} slot="LayoutOptionsPanel">
            <block.Panel />
          </SlotBoundary>
        </section>
      ))}
    </div>
  )
}
