import type { ComponentType, ReactElement } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { stubFetchRoutes } from '@/test/fetch'
import { renderWithProviders } from '@/test/utils'
// TideLayout first: it loads the registry, which must not meet this module's index half-evaluated.
import { TideLayout } from './TideLayout'
import { TideChatHeader } from './TideChatHeader'
import { MinimalLayout } from './MinimalLayout'
import { MinimalChatHeader } from './MinimalChatHeader'
import { TideDetails } from './TideDetails'
import { ContextBody } from '@/components/chat/ContextDrawer'
import { GlassLayout } from './GlassLayout'
import { GlassSettings } from './GlassSettings'
import { WallpaperSettings } from './WallpaperSettings'
import { glassBlur, glassDim, glassOpacity, resetGlassLook } from './glassLook'
import { CUSTOM_WALLPAPER, wallpaperPref } from './wallpaper'
import { TERMINAL_SCENES } from '@/components/chat/terminalScenes'
import { pickableLayouts, setLayout, useActiveLayout } from '@/lib/layout'
import { useLayoutParts } from '@/lib/layoutParts'
import { setChrome } from '@/lib/chrome'
import { applyTheme, CORE_THEMES } from '@/lib/theme'
import { flushAction, undoAction } from '@/lib/pendingAction'
import { closeShareDialog, useShareDialogChatId, useSharePage } from '@/lib/shareDialog'
import { coreLayouts } from '.'
import { placeSidebar } from '@/test/sidebar'

const now = new Date().toISOString()

const quota = { id: 'quota', title: 'Raise the quota cap', source: 'dashboard', vessel: 'session-quota', createdAt: now }

function stubApi() {
  return stubFetchRoutes({
    '/api/sidebar': placeSidebar([quota], '/api/sidebar'),
    '/api/sessions': { items: [] },
    '/api/machines': [],
    '/api/users': { items: [{ email: 'riley@example.com', name: 'Riley Quinn' }] },
  })
}

function Page() {
  return <p data-testid="page">{useLocation().pathname}</p>
}

function renderLayout(Layout: ComponentType, path = '/', page: ReactElement = <Page />) {
  return renderWithProviders(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route element={<Layout />}>
          <Route path="*" element={page} />
        </Route>
      </Routes>
    </MemoryRouter>,
  )
}

describe("core's Tide layouts", () => {
  afterEach(() => {
    setLayout('tide')
    setChrome('topBar', true)
    setChrome('sidebar', true)
  })

  it('makes Tide the default layout and its pair the themes System resolves to', () => {
    expect(coreLayouts().filter((l) => l.default).map((l) => l.id)).toEqual(['tide'])
    expect(CORE_THEMES.filter((t) => t.default).map((t) => t.id)).toEqual(['tide-light', 'tide-dark'])
  })

  it.each([
    ['default', 'tide'],
    ['gone', 'tide'],
    ['minimal', 'minimal'],
  ])('draws a stored %s layout as %s, so a reader on the retired Classic lands on Tide', (stored, want) => {
    act(() => setLayout(stored))
    expect(renderHook(() => useActiveLayout().id).result.current).toBe(want)
  })

  it.each([
    ['Tide', '/', TideLayout],
    ['Tide', '/inbox', TideLayout],
    ['Tide', '/settings', TideLayout],
    ['Minimal', '/', MinimalLayout],
    ['Minimal', '/inbox', MinimalLayout],
  ])('offers the rail back in %s on %s to a reader who hid only it, as the classic top bar let them', (_, path, Layout) => {
    stubApi()
    act(() => setChrome('topBar', false))
    renderLayout(Layout, path)
    expect(screen.queryByRole('navigation', { name: 'Sections' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Show the nav rail' }))
    expect(screen.getByRole('navigation', { name: 'Sections' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Show the nav rail' })).not.toBeInTheDocument()
  })

  it.each(['/', '/chat/session-quota'])('offers the chat list back in Minimal on %s once its sash dragged it shut', (path) => {
    stubApi()
    act(() => setChrome('sidebar', false))
    const header = (
      <MinimalChatHeader
        chat={{ id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now }}
        sessionKey=""
        title="Raise the quota cap"
        canRetitle={false}
        isMobile={false}
        onBack={() => {}}
        drawer={{ open: false, onToggle: () => {} }}
      />
    )
    renderLayout(MinimalLayout, path, path === '/' ? <Page /> : header)
    expect(screen.queryByRole('link', { name: 'New chat' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /Show chats/ }))
    expect(screen.getByRole('link', { name: 'New chat' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Show chats/ })).not.toBeInTheDocument()
  })

  it('toggles the chat list with ⌘\\ in Minimal', () => {
    stubApi()
    renderLayout(MinimalLayout)
    fireEvent.keyDown(window, { key: '\\', metaKey: true })
    expect(screen.getByRole('button', { name: /Show chats/ })).toBeInTheDocument()
  })

  it('jumps to a chat from the palette ⌘K opens', async () => {
    stubApi()
    renderLayout(TideLayout)
    fireEvent.keyDown(window, { key: 'k', metaKey: true })
    const input = await screen.findByRole('combobox')
    fireEvent.change(input, { target: { value: 'quota' } })
    expect(await screen.findByRole('option', { name: /Raise the quota cap/ })).toBeInTheDocument()
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(screen.getByTestId('page')).toHaveTextContent('/chat/session-quota')
  })

  it('keeps every vessel control in the vessel card', async () => {
    stubApi()
    const session = {
      name: 'session-quota', phase: 'Running', ready: true, mode: 'cli', createdAt: now,
      startTime: now, lastActive: now, idleTimeoutMinutes: 60, url: 'https://t.example/', chat: 'quota',
    } as const
    renderWithProviders(
      <MemoryRouter>
        <TideDetails chat={{ id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now }} session={session} />
      </MemoryRouter>,
    )
    expect(screen.getByText('Sleeps in')).toBeInTheDocument()
    expect(screen.getByText('59m')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Vessel actions' }))
    expect(await screen.findByRole('button', { name: /New chat on this vessel/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Restart pod/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Transfer ownership/ })).toBeInTheDocument()
    fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Escape' })
    fireEvent.click(screen.getByRole('button', { name: '59m' }))
    expect(await screen.findByText('Idle timeout')).toBeInTheDocument()
    expect(screen.queryByText('More')).not.toBeInTheDocument()
  })

  it('undoes a restart that stops only this chat, and names the others before one that stops them', async () => {
    const chats = [
      { id: 'mine', title: 'Rename the env var', source: 'dashboard', vessel: 'session-shared', sessionKey: 'k-mine', createdAt: now },
      { id: 'theirs', title: 'Quick question about retries', source: 'dashboard', vessel: 'session-shared', sessionKey: 'k-theirs', createdAt: now },
    ]
    const calls = stubFetchRoutes({ '/api/chats/k-mine': { ...chats[0], siblings: [{ id: 'theirs', title: chats[1].title }] }, '/api/machines': [] })
    const session = {
      name: 'session-shared', phase: 'Running', ready: true, mode: 'cli', createdAt: now, startTime: now, lastActive: now,
      chats: { mine: { activity: 'idle' }, theirs: { activity: 'busy', activitySince: now, lastActive: now } },
    } as const
    renderWithProviders(
      <MemoryRouter>
        <TideDetails chat={chats[0]} session={session} />
      </MemoryRouter>,
    )
    await vi.waitFor(() => expect(calls.some((c) => c.url.startsWith('/api/chats'))).toBe(true))
    fireEvent.click(screen.getByRole('button', { name: 'Vessel actions' }))
    fireEvent.click(await screen.findByRole('button', { name: /Restart pod/ }))
    expect(await screen.findByText('Restarts all 2 chats on session-shared.')).toBeInTheDocument()
    expect(screen.getByText('Quick question about retries')).toBeInTheDocument()
    expect(screen.getByText('Working · its turn stops')).toBeInTheDocument()
    expect(calls.some((c) => c.url.includes('/restart'))).toBe(false)
  })

  it('shows a deleted vessel as gone, with nothing to wake', () => {
    stubApi()
    renderWithProviders(
      <MemoryRouter>
        <TideDetails chat={{ id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now }} gone="deleted" />
      </MemoryRouter>,
    )
    expect(screen.getByText('Deleted')).toBeInTheDocument()
    expect(screen.queryByText('Sleeping')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Wake/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Vessel actions' })).not.toBeInTheDocument()
  })

  it.each([
    ['TideDetails', TideDetails],
    ['ContextBody', ContextBody],
  ])('reads only the paginated message tail and labels recent-turn stats in %s', async (_, Drawer) => {
    const recent = new Date(Date.now() - 10_000).toISOString()
    const fiveMinAgo = new Date(Date.now() - 5 * 60_000).toISOString()
    const calls = stubFetchRoutes({
      '/api/chats/quota/messages?limit=50': {
        hasMore: true,
        items: [
          { seq: 1, role: 'assistant', text: 'a', createdAt: recent, usage: { input: 1000, output: 100 } },
          { seq: 2, role: 'assistant', text: 'b', createdAt: recent, usage: { input: 2000, output: 100 } },
        ],
      },
      '/api/chats': { items: [] },
      '/api/machines': [],
    })
    const sleepingJustNow = {
      name: 'session-quota', phase: 'Sleeping', ready: false, mode: 'cli', createdAt: recent, lastActive: recent,
    } as const
    const { rerender } = renderWithProviders(
      <MemoryRouter>
        <Drawer chat={{ id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: recent }} session={sleepingJustNow} />
      </MemoryRouter>,
    )
    if (Drawer === ContextBody) {
      expect(await screen.findByText('tokens in context')).toBeInTheDocument()
      expect(screen.getByText(/peak \(recent\)/)).toBeInTheDocument()
      expect(screen.getByText(/generated \(recent\)/)).toBeInTheDocument()
    } else {
      expect(await screen.findByText('recent turns')).toBeInTheDocument()
      expect(screen.queryByText(/just now ago/i)).not.toBeInTheDocument()
      expect(screen.getAllByText('just now').length).toBeGreaterThanOrEqual(2)
      rerender(
        <MemoryRouter>
          <Drawer
            chat={{ id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: fiveMinAgo }}
            session={{ ...sleepingJustNow, lastActive: fiveMinAgo }}
          />
        </MemoryRouter>,
      )
      expect(screen.getByText('5m ago')).toBeInTheDocument()
    }
    expect(calls.some((c) => c.url === '/api/chats/quota/messages')).toBe(false)
    expect(calls.some((c) => c.url === '/api/chats/quota/messages?limit=50')).toBe(true)
  })

  it.each([
    ['TideDetails viewOnly', TideDetails, { id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now, viewOnly: true }, undefined],
    ['TideDetails gone', TideDetails, { id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now }, 'deleted' as const],
    ['ContextBody viewOnly', ContextBody, { id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now, viewOnly: true }, undefined],
    ['ContextBody gone', ContextBody, { id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now }, 'deleted' as const],
  ])('hides Vessel actions, Transfer, and Compact in %s', async (_, Drawer, chat, gone) => {
    stubFetchRoutes({
      '/api/chats/quota/messages?limit=50': {
        hasMore: false,
        items: [
          { seq: 1, role: 'assistant', text: 'a', createdAt: now, usage: { input: 1000, output: 100 } },
          { seq: 2, role: 'assistant', text: 'b', createdAt: now, usage: { input: 2000, output: 100 } },
        ],
      },
      '/api/chats': { items: [] },
      '/api/sessions': { items: [] },
      '/api/machines': [],
      '/api/users': { items: [{ email: 'riley@example.com', name: 'Riley Quinn' }] },
    })
    const running = { name: 'session-quota', phase: 'Running', ready: true, mode: 'cli', createdAt: now } as const
    renderWithProviders(
      <MemoryRouter>
        <Drawer chat={chat} session={running} gone={gone} />
      </MemoryRouter>,
    )
    expect(await screen.findByText(Drawer === TideDetails ? 'Activity' : 'tokens in context')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Vessel actions' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Transfer ownership/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /compact/i })).not.toBeInTheDocument()
  })

  it('heads the chat with its title alone, no owner or model eyebrow', async () => {
    stubApi()
    const session = {
      name: 'session-quota', phase: 'Running', ready: true, mode: 'cli', createdAt: now,
      ownerName: 'riley@example.com', ownerEmail: 'riley@example.com',
    } as const
    renderWithProviders(
      <MemoryRouter>
        <TideChatHeader
          chat={{ id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now }}
          session={session}
          sessionKey=""
          title="Raise the quota cap"
          canRetitle={false}
          isMobile={false}
          onBack={() => {}}
          drawer={{ open: true, onToggle: () => {} }}
        />
      </MemoryRouter>,
    )
    expect(await screen.findByRole('heading', { name: 'Raise the quota cap' })).toBeInTheDocument()
    expect(screen.queryByText(/Riley|example\.com/)).not.toBeInTheDocument()
  })

  it('keeps the views, Share and the details toggle in the bar; chat actions live in the row menu', () => {
    stubApi()
    const header = (chat: Parameters<typeof TideChatHeader>[0]['chat']) => (
      <MemoryRouter>
        <TideChatHeader
          chat={chat}
          sessionKey=""
          title="Raise the quota cap"
          canRetitle={false}
          isMobile={false}
          onBack={() => {}}
          fork={{ onFork: () => {}, pending: false }}
          pinToView={{ pinned: false, onToggle: () => {} }}
          drawer={{ open: true, onToggle: () => {} }}
        />
      </MemoryRouter>
    )
    const { unmount } = renderWithProviders(header({ id: 'quota', source: 'dashboard', vessel: 'v', createdAt: now }))
    expect(screen.queryByRole('button', { name: /Fork|Mark as done|Pin/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /Add to my list/ })).toBeNull()
    unmount()
    renderWithProviders(header({ id: 'shared', source: 'dashboard', vessel: 'v', createdAt: now, ownerEmail: 'mona@example.com', inMyList: false }))
    expect(screen.getByRole('button', { name: /Add to my list/ })).toBeInTheDocument()
  })

  it.each([
    ['TideDetails', TideDetails],
    ['ContextBody', ContextBody],
  ])('heads %s with who has access and whether the session is shared, and manages it in the dialog', async (_, Drawer) => {
    stubFetchRoutes({
      '/api/chats/quota/shares': {
        items: [{ id: 'u-ada', email: 'ada@example.com', name: 'Ada', role: 'viewer', via: 'share' }],
        visibility: 'private',
        vessel: { name: 'session-quota', shared: false, childVessels: 0 },
      },
      '/api/sessions/session-quota/shared-policy': { ceiling: {}, defaults: {}, overrides: {}, effective: {} },
      '/api/machines': [],
    })
    renderWithProviders(
      <MemoryRouter>
        <Drawer chat={{ id: 'quota', source: 'dashboard', vessel: 'session-quota', createdAt: now }} />
      </MemoryRouter>,
    )
    expect(await screen.findByText('Shared with 1 person')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Manage' }))
    expect(renderHook(() => [useShareDialogChatId(), useSharePage()]).result.current).toEqual(['quota', 'access'])
    act(() => closeShareDialog())
    fireEvent.click(await screen.findByRole('button', { name: 'Private session' }))
    expect(renderHook(() => [useShareDialogChatId(), useSharePage()]).result.current).toEqual(['quota', 'session'])
    act(() => closeShareDialog())
  })

  it('offers Minimal beside Tide, with the chat list in Chat and only the rail elsewhere', async () => {
    expect(coreLayouts().map((l) => l.id)).toEqual(['tide', 'minimal', 'glass'])
    stubApi()
    const inbox = renderLayout(MinimalLayout, '/inbox')
    expect(screen.queryByRole('link', { name: 'New chat' })).not.toBeInTheDocument()
    inbox.unmount()
    renderLayout(MinimalLayout, '/')
    expect(screen.getByRole('link', { name: 'New chat' })).toBeInTheDocument()
    expect(screen.queryByRole('tablist', { name: 'Whose chats' })).not.toBeInTheDocument()
    expect(await screen.findByText('Raise the quota cap')).toBeInTheDocument()
  })
})

describe('the Glass theme', () => {
  afterEach(() => {
    wallpaperPref.set(TERMINAL_SCENES[0].id)
    resetGlassLook()
    setLayout('tide')
    applyTheme('tide-light')
  })

  function renderGlass(page = <Page />) {
    stubApi()
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    return renderLayout(GlassLayout, '/chat/quota', page)
  }

  it('floats the picked layout, Tide by default, as islands over the picked wallpaper', () => {
    const { container } = renderGlass()
    const root = container.querySelector<HTMLElement>('.glass-layout')!
    expect(root).toHaveClass('tide-layout')
    expect(root.style.getPropertyValue('--glass-wallpaper')).toContain(TERMINAL_SCENES[0].wallpaper)
    expect(container.querySelectorAll('.glass-island > nav, .glass-island > aside, main.glass-island')).toHaveLength(3)
    act(() => wallpaperPref.set(TERMINAL_SCENES[1].id))
    expect(root.style.getPropertyValue('--glass-wallpaper')).toContain(TERMINAL_SCENES[1].wallpaper)
  })

  it('draws the islands as see-through, blurred and dimmed as the reader sets them', () => {
    const { container } = renderGlass()
    const root = container.querySelector<HTMLElement>('.glass-layout')!
    const look = () => ['--glass-opacity', '--glass-blur', '--glass-dim'].map((p) => root.style.getPropertyValue(p))
    expect(look()).toEqual(['58%', '24px', '0%'])
    act(() => {
      glassOpacity.set(85)
      glassBlur.set(6)
      glassDim.set(30)
    })
    expect(look()).toEqual(['85%', '6px', '30%'])
  })

  it('keeps the transparency on this device, in range, until reset', () => {
    render(<GlassSettings />)
    const reset = screen.getByRole('button', { name: /Reset to default/ })
    expect(reset).toBeDisabled()
    fireEvent.change(screen.getByRole('slider', { name: 'Opacity' }), { target: { value: '90' } })
    expect(localStorage.getItem('poseidon.glassOpacity')).toBe('90')
    expect(screen.getByRole('slider', { name: 'Opacity' })).toHaveAttribute('aria-valuetext', '90%')
    act(() => glassBlur.set(500))
    expect(screen.getByRole('slider', { name: 'Blur' })).toHaveAttribute('aria-valuetext', '48 px')
    fireEvent.click(reset)
    expect([glassOpacity.get(), glassBlur.get(), glassDim.get()]).toEqual([58, 24, 0])
    expect(reset).toBeDisabled()
  })

  it('floats Minimal once the reader picks it, and Tide for the retired Classic', () => {
    act(() => setLayout('default'))
    const { container, unmount } = renderGlass()
    expect(container.querySelector('.glass-layout')).toHaveClass('tide-layout')
    unmount()
    act(() => setLayout('minimal'))
    expect(renderGlass().container.querySelector('.glass-layout')).toHaveClass('minimal-layout')
  })

  it("keeps the picked layout's parts and adds the wallpaper's scene for the terminal and the glass", () => {
    function Parts() {
      const parts = useLayoutParts()
      return <p data-testid="parts">{`${parts.transcript} ${parts.terminal?.id} ${parts.glass}`}</p>
    }
    renderGlass(<Parts />)
    expect(screen.getByTestId('parts')).toHaveTextContent('document night true')
  })

  it('brings its own layout, which the layout picker leaves out', () => {
    const { result } = renderHook(() => useActiveLayout().id)
    expect(result.current).toBe('tide')
    act(() => applyTheme('glass'))
    expect(result.current).toBe('glass')
    expect(pickableLayouts().map((l) => l.id)).toEqual(expect.arrayContaining(['tide', 'minimal']))
    expect(pickableLayouts().map((l) => l.id)).not.toContain('glass')
  })

  it("hands the terminal the picked wallpaper's colours, Night's for your own image", () => {
    function Scene() {
      return <p data-testid="scene">{useLayoutParts().terminal?.id}</p>
    }
    renderGlass(<Scene />)
    expect(screen.getByTestId('scene')).toHaveTextContent('night')
    act(() => wallpaperPref.set('dusk'))
    expect(screen.getByTestId('scene')).toHaveTextContent('dusk')
    act(() => wallpaperPref.set(CUSTOM_WALLPAPER))
    expect(screen.getByTestId('scene')).toHaveTextContent('night')
  })

  it('keeps a picked wallpaper on this device', () => {
    render(<WallpaperSettings />)
    fireEvent.click(screen.getByRole('button', { name: /^Dusk/ }))
    expect(screen.getByRole('button', { name: /^Dusk/ })).toHaveAttribute('aria-pressed', 'true')
    expect(localStorage.getItem('poseidon.glassWallpaper')).toBe('dusk')
  })

  it('keeps several of your own images, switches between them and removes any of them', async () => {
    const kept = new Map<string, Blob>()
    const req = <T,>(result: () => T) => {
      const r = {} as IDBRequest<T> & { onsuccess?: () => void }
      queueMicrotask(() => {
        Object.assign(r, { result: result() })
        r.onsuccess?.()
      })
      return r
    }
    const store = {
      put: (blob: Blob, key: string) => req(() => kept.set(key, blob)),
      delete: (key: string) => req(() => kept.delete(key)),
      getAll: () => req(() => [...kept.values()]),
      getAllKeys: () => req(() => [...kept.keys()]),
    }
    vi.stubGlobal('indexedDB', { open: () => req(() => ({ transaction: () => ({ objectStore: () => store }) })) })
    const { createObjectURL, revokeObjectURL } = URL
    let n = 0
    URL.createObjectURL = () => `blob:${++n}`
    URL.revokeObjectURL = () => {}
    const { container } = render(<WallpaperSettings />)
    const input = container.querySelector<HTMLInputElement>('input[type=file]')!
    const upload = (name: string) => fireEvent.change(input, { target: { files: [new File(['x'], name, { type: 'image/png' })] } })

    upload('a.png')
    await screen.findByRole('button', { name: /^Your image/ })
    upload('b.png')
    expect(await screen.findByRole('button', { name: /^Your image 2/ })).toHaveAttribute('aria-pressed', 'true')
    expect(kept.size).toBe(2)

    fireEvent.click(screen.getByRole('button', { name: /^Your image 1/ }))
    expect(screen.getByRole('button', { name: /^Your image 1/ })).toHaveAttribute('aria-pressed', 'true')
    expect(wallpaperPref.get()).toBe(CUSTOM_WALLPAPER)

    fireEvent.click(screen.getByRole('button', { name: /^Dusk/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Remove Your image 2' }))
    expect(screen.queryByRole('button', { name: /^Your image 2/ })).toBeNull()
    expect(kept.size).toBe(2)
    act(() => flushAction())
    await waitFor(() => expect(kept.size).toBe(1))
    expect(wallpaperPref.get()).toBe('dusk')

    fireEvent.click(screen.getByRole('button', { name: 'Remove Your image' }))
    act(() => {
      undoAction()
    })
    expect(screen.getByRole('button', { name: /^Your image/ })).toBeInTheDocument()
    expect(kept.size).toBe(1)
    Object.assign(URL, { createObjectURL, revokeObjectURL })
  })
})
