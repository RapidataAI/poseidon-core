import type { ReactNode } from 'react'
import '@/modules/install'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, renderHook, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Sparkles } from 'lucide-react'
import { TERMINAL_SCENES } from '@/components/chat/terminalScenes'
import { setLayout } from '@/lib/layout'
import { applyTheme } from '@/lib/theme'
import { LayoutPartsProvider } from '@/lib/layoutParts'
import { contributors, settingsContributions } from '@/modules/slots'
import type { CredentialSlotEntry, SettingsBlock } from '@/modules/types'
import { stubFetchRoutes, type FetchRoute } from '@/test/fetch'
import { SettingsPage } from './SettingsPage'
import { buildSettings, type SettingsSection } from './settingsSections'

const extra = vi.hoisted(() => ({ credentials: [] as CredentialSlotEntry[] }))

vi.mock('@/lib/agentCatalog', async (load) => {
  const actual = await load<typeof import('@/lib/agentCatalog')>()
  return {
    ...actual,
    agentCatalog: (...args: Parameters<typeof actual.agentCatalog>) => {
      const base = actual.agentCatalog(...args)
      return extra.credentials.length ? { ...base, credentials: [...base.credentials, ...extra.credentials] } : base
    },
  }
})

afterEach(() => {
  extra.credentials = []
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

function mount(url: string, sections?: SettingsSection[], modules: Omit<FetchRoute, 'match'> = { status: 403, body: { error: 'forbidden' } }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  stubFetchRoutes([
    { match: (p) => p === '/api/settings/modules', ...modules },
    { match: (p) => p === '/api/secrets', body: { secrets: [], writable: ['user'] } },
    { match: (p) => p === '/api/packs', body: { packs: [{ name: 'user/riley', scope: 'user', skills: [], rules: [], required: true, on: true, rev: 0 }], settings: {}, outputStyles: [] } },
    { match: (p) => p === '/api/memory', body: { pack: 'memory/riley', rev: 0, files: [] } },
  ])
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[url]}>
        <Routes>
          <Route path="/settings" element={<SettingsPage sections={sections} />} />
          <Route path="/settings/:section" element={<SettingsPage sections={sections} />} />
          <Route path="/settings/modules/:module" element={<SettingsPage sections={sections} />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

describe('Settings sections', () => {
  const ids = (sections: SettingsSection[]) => Object.fromEntries(sections.map((s) => [s.slug, s.blocks.map((b) => b.id)]))
  const sparkles = (over: Partial<SettingsBlock>): SettingsBlock => ({
    section: 'look',
    id: 'sparkles',
    title: 'Sparkles',
    blurb: 'Glitter on everything.',
    Panel: () => <p>sparkle panel</p>,
    ...over,
  })

  it("draws a layer's module block under that layer's page, with no rail entry of its own", async () => {
    mount('/settings/you', buildSettings([sparkles({ section: 'you' })]))
    expect(await screen.findByText('sparkle panel')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Sparkles' })).not.toBeInTheDocument()
  })

  // A Connect callback redirects to /settings with a module slot's callbackParam.
  it('lands a module connect callback on API keys, on the tab that holds it', async () => {
    extra.credentials = [
      { id: 'vcs', order: 100, kind: 'account', callbackParam: 'vcs', Slot: () => <div>VCS connect</div> },
    ]
    mount('/settings?vcs=connected')
    expect(await screen.findByRole('tab', { name: /^Other services/ })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('VCS connect')).toBeInTheDocument()
  })

  it("shows a layout's own option under the picker only while that layout is drawn", async () => {
    setLayout('tide')
    mount('/settings/look')
    expect(await screen.findByRole('heading', { name: 'Dashboard layout' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Wallpaper' })).not.toBeInTheDocument()
    cleanup()
    applyTheme('glass')
    try {
      mount('/settings/look')
      expect(await screen.findByRole('heading', { name: 'Wallpaper' })).toBeInTheDocument()
      expect(screen.getByText('Options for Tide · Glass')).toBeInTheDocument()
    } finally {
      applyTheme('tide-light')
    }
  })

  it('drops the section of a contributor that is off', () => {
    expect(contributors().some((c) => c.id === 'mcp')).toBe(true)
    const withoutMcp = contributors().filter((c) => c.id !== 'mcp')
    expect(Object.keys(ids(buildSettings(settingsContributions(withoutMcp))))).not.toContain('mcp-servers')
  })

  it('puts a module block last in its section, and a new section last on the rail, under its group', () => {
    const sections = buildSettings([sparkles({}), sparkles({ section: 'widgets', id: 'widgets', title: 'Widgets', sectionLabel: 'Widgets', sectionIcon: Sparkles, sectionGroup: 'Admin' })])
    expect(ids(sections).look).toEqual(['layouts', 'wallpaper', 'transparency', 'layout', 'theme', 'typography', 'code-size', 'code-theme', 'terminal', 'top-bar', 'sparkles'])
    expect(sections.at(-1)).toMatchObject({ slug: 'widgets', label: 'Widgets', icon: Sparkles, group: 'Admin' })
  })

  it('hides a block while its visibility hook says so', async () => {
    let visible = false
    const sections = buildSettings([
      sparkles({ section: 'widgets', id: 'plain', title: 'Plain' }),
      sparkles({ section: 'widgets', useVisible: () => visible }),
    ])
    mount('/settings/widgets', sections)
    expect(await screen.findByRole('heading', { name: 'Plain' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Sparkles' })).not.toBeInTheDocument()
    cleanup()
    visible = true
    mount('/settings/widgets', sections)
    expect(await screen.findByRole('heading', { name: 'Sparkles' })).toBeInTheDocument()
  })

  const watch = { id: 'watch', title: 'Watch', settings: [{ key: 'LIMIT', label: 'Limit', kind: 'int', default: '5', value: '5', source: 'default' }] }

  it.each([
    { name: "opens a module's settings", url: '/settings/modules/watch', modules: { body: [watch] }, heading: 'Watch', entry: true },
    { name: 'sends an unknown module to the first section', url: '/settings/modules/gone', modules: { body: [watch] }, heading: 'Dashboard layout', entry: true },
    { name: 'shows no module to someone who manages none', url: '/settings/modules/watch', modules: undefined, heading: 'Dashboard layout', entry: false },
    { name: 'keeps the page when the settings cannot be read', url: '/settings/modules/watch', modules: { status: 500, body: {} }, text: "Could not load this module's settings.", entry: false },
  ])('$name', async ({ url, modules, heading, text, entry }) => {
    mount(url, undefined, modules)
    expect(await (heading ? screen.findByRole('heading', { name: heading }) : screen.findByText(text!))).toBeInTheDocument()
    expect(screen.queryAllByRole('link', { name: 'Watch' })).toHaveLength(entry ? 1 : 0)
    expect(screen.queryAllByText('Modules')).toHaveLength(entry ? 1 : 0)
  })

  it('puts Modules right after Admin and apart from contributed sections, one called modules included', async () => {
    const sections = buildSettings([
      sparkles({ section: 'modules', sectionLabel: 'Mods' }),
      sparkles({ section: 'widgets', sectionLabel: 'Widgets', sectionGroup: 'Admin' }),
    ])
    mount('/settings/modules/watch', sections, { body: [watch] })
    const open = await screen.findByRole('link', { name: 'Watch' })
    const names = screen.getAllByRole('link').map((l) => l.textContent)
    expect(names.slice(-3)).toEqual(['Widgets', 'Watch', 'Mods'])
    expect(screen.getAllByRole('link', { current: 'page' })).toEqual([open])
  })

  it('drops the modules of someone who may no longer manage them', async () => {
    let answer = json([watch])
    const client = mount('/settings/modules/watch', undefined, { respond: () => answer.clone() })
    expect(await screen.findByRole('heading', { name: 'Watch' })).toBeInTheDocument()
    answer = json({ error: 'forbidden' }, 403)
    await client.invalidateQueries({ queryKey: ['module-settings'] })
    expect(await screen.findByRole('heading', { name: 'Dashboard layout' })).toBeInTheDocument()
    expect(client.getQueryData(['module-settings'])).toEqual([])
  })

  it('hides the Terminal choice while the layout sets the terminal itself', () => {
    const terminal = buildSettings(settingsContributions()).flatMap((s) => s.blocks).find((b) => b.id === 'terminal')!
    expect(renderHook(() => terminal.useVisible?.()).result.current).toBe(true)
    const wrapper = ({ children }: { children: ReactNode }) => (
      <LayoutPartsProvider value={{ terminal: TERMINAL_SCENES[0] }}>{children}</LayoutPartsProvider>
    )
    expect(renderHook(() => terminal.useVisible?.(), { wrapper }).result.current).toBe(false)
  })
})
