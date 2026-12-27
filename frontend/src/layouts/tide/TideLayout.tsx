import { useState, type ReactNode } from 'react'
import { Outlet, useLocation, useNavigate } from 'react-router-dom'
import { CommandPalette } from '@/components/CommandPalette'
import { MobileTabBar } from '@/components/MobileTabBar'
import { toggleChrome, toggleZen, useChrome } from '@/lib/chrome'
import { useKeyCommand } from '@/lib/keymap'
import { LayoutPartsProvider, type LayoutParts } from '@/lib/layoutParts'
import { navGroupAt } from '@/lib/navTabs'
import { cn } from '@/lib/utils'
import { GlassFrame, GlassIsland } from './GlassFrame'
import { LeaveZenButton, ShowRailButton } from './TideChatActions'
import { TideChatHeader } from './TideChatHeader'
import { TideChatPane } from './TideChatPane'
import { TideDetails } from './TideDetails'
import { NavRail } from './NavRail'
import { useSectionPaneGroup } from './sectionPane'
import { TideSectionPane } from './TideSectionPane'

const PARTS: LayoutParts = {
  ChatHeader: TideChatHeader,
  transcript: 'document',
  chatList: { compact: true },
  drawer: { title: 'Details', Body: TideDetails, fullHeight: true, defaultOpen: true },
}

// TideLayout is the Tide frame: the nav rail, the compact chat column and the page, with
// each reply read as prose under a byline. On a phone it is core's single surface over the tab bar.
export function TideLayout({ glass = false }: { glass?: boolean }) {
  const { pathname } = useLocation()
  const chrome = useChrome()
  const [paletteOpen, setPaletteOpen] = useState(false)
  const isDrillDown = pathname.startsWith('/chat/') || pathname === '/new'
  const inChat = navGroupAt(pathname)?.id === 'chat'
  const paneGroup = useSectionPaneGroup()
  const navigate = useNavigate()
  useKeyCommand('palette.open', () => setPaletteOpen(true))
  useKeyCommand('frame.zen', toggleZen)
  useKeyCommand('frame.sidebar', () => toggleChrome('sidebar'))
  useKeyCommand('chat.new', () => {
    navigate('/')
  })
  const island = (part: ReactNode) => (glass ? <GlassIsland>{part}</GlassIsland> : part)

  const frame = (
    <>
      <div className={cn('flex min-h-0 flex-1', glass && 'gap-2')}>
        {chrome.topBar && island(<NavRail />)}
        {chrome.sidebar &&
          island(inChat ? <TideChatPane onPalette={() => setPaletteOpen(true)} /> : <TideSectionPane onPalette={() => setPaletteOpen(true)} />)}
        <main className={cn('relative flex min-w-0 flex-1 flex-col', glass && 'glass-island overflow-hidden')}>
          <div className="flex min-h-0 flex-1 flex-col">
            <Outlet />
          </div>
        </main>
      </div>
      {!isDrillDown && (glass ? <div className="glass-island flex-none md:hidden"><MobileTabBar /></div> : <MobileTabBar />)}
      {/* A chat's header bar carries this button inline, where a floating one would cover its crumb. */}
      {!chrome.topBar && !chrome.sidebar && !pathname.startsWith('/chat/') && (
        <LeaveZenButton className="fixed left-1.5 top-1.5 z-50 bg-surface-panel/80 opacity-40 backdrop-blur hover:opacity-100" />
      )}
      {/* Where no column draws one (a one-page group), the rail's way back floats like zen's. */}
      {chrome.sidebar && !inChat && !paneGroup && (
        <ShowRailButton className="fixed left-1.5 top-1.5 z-50 bg-surface-panel/80 opacity-40 backdrop-blur hover:opacity-100" />
      )}
      <CommandPalette open={paletteOpen} onOpenChange={setPaletteOpen} />
    </>
  )

  return (
    <LayoutPartsProvider value={PARTS}>
      {glass ? (
        <GlassFrame className="tide-layout flex h-full flex-col gap-2 p-1.5 text-text-body md:p-2">{frame}</GlassFrame>
      ) : (
        <div className="tide-layout flex h-full flex-col bg-surface-app text-text-body">{frame}</div>
      )}
    </LayoutPartsProvider>
  )
}
