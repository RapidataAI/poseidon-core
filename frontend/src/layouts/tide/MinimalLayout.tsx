import { useState, type ReactNode } from 'react'
import { Link, Outlet, useLocation } from 'react-router-dom'
import { SquarePen } from 'lucide-react'
import { ChatList } from '@/components/ChatList'
import { CommandPalette } from '@/components/CommandPalette'
import { MobileTabBar } from '@/components/MobileTabBar'
import { Sidebar } from '@/components/Sidebar'
import { toggleChrome, toggleZen, useChrome } from '@/lib/chrome'
import { useKeyCommand } from '@/lib/keymap'
import { LayoutPartsProvider, type LayoutParts } from '@/lib/layoutParts'
import { navGroupAt } from '@/lib/navTabs'
import { cn } from '@/lib/utils'
import { GlassFrame, GlassIsland } from './GlassFrame'
import { MinimalChatHeader } from './MinimalChatHeader'
import { NavRail } from './NavRail'
import { ShowChatListButton, ShowRailButton } from './TideChatActions'

const PARTS: LayoutParts = {
  ChatHeader: MinimalChatHeader,
  drawer: { title: 'Details' },
}

// MinimalLayout is an icon rail, the chat list and the page, with no borders between them.
// Everything else (search, CLI, theme) sits behind ⌘K and Settings.
export function MinimalLayout({ glass = false }: { glass?: boolean }) {
  const { pathname } = useLocation()
  const chrome = useChrome()
  const [paletteOpen, setPaletteOpen] = useState(false)
  const isDrillDown = pathname.startsWith('/chat/') || pathname === '/new'
  const inChat = navGroupAt(pathname)?.id === 'chat'
  useKeyCommand('palette.open', () => setPaletteOpen(true))
  useKeyCommand('frame.zen', toggleZen)
  useKeyCommand('frame.sidebar', () => toggleChrome('sidebar'))
  const island = (part: ReactNode) => (glass ? <GlassIsland>{part}</GlassIsland> : part)

  const frame = (
    <>
      <div className={cn('flex min-h-0 flex-1', glass && 'gap-2')}>
        {chrome.topBar && island(<NavRail compact />)}
        {chrome.sidebar &&
          inChat &&
          island(
            <Sidebar
              header={
                <div className="flex items-center justify-between gap-2 px-3 pb-1 pt-3">
                  <ShowRailButton />
                  <span className="min-w-0 flex-1 type-heading text-text-strong">Chats</span>
                  <Link
                    to="/"
                    aria-label="New chat"
                    title="New chat"
                    className="flex size-7 items-center justify-center rounded-md text-text-muted hover:bg-surface-hover hover:text-text-strong"
                  >
                    <SquarePen size={15} />
                  </Link>
                </div>
              }
            >
              <ChatList query="" keyboard />
            </Sidebar>,
          )}
        <main className={cn('relative flex min-w-0 flex-1 flex-col', glass && 'glass-island overflow-hidden')}>
          <Outlet />
          {inChat && !pathname.startsWith('/chat/') && (
            <ShowChatListButton className="absolute left-1.5 top-1.5 z-50 bg-surface-panel/80 opacity-40 backdrop-blur hover:opacity-100" />
          )}
        </main>
      </div>
      {!isDrillDown && (glass ? <div className="glass-island flex-none md:hidden"><MobileTabBar /></div> : <MobileTabBar />)}
      {/* A chat's header carries this button inline, where a floating one would cover its title. */}
      {!(chrome.sidebar && inChat) && !pathname.startsWith('/chat/') && (
        <ShowRailButton className="fixed left-1.5 top-1.5 z-50 bg-surface-panel/80 opacity-40 backdrop-blur hover:opacity-100" />
      )}
      <CommandPalette open={paletteOpen} onOpenChange={setPaletteOpen} />
    </>
  )

  return (
    <LayoutPartsProvider value={PARTS}>
      {glass ? (
        <GlassFrame className="minimal-layout flex h-full flex-col gap-2 p-1.5 text-text-body md:p-2">{frame}</GlassFrame>
      ) : (
        <div className="minimal-layout flex h-full flex-col bg-surface-app text-text-body">{frame}</div>
      )}
    </LayoutPartsProvider>
  )
}
