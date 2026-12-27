import { BackButton, DrawerToggle, SideControls, StatusPill, type ChatHeaderProps } from '@/components/chat/ChatHeader'
import { MediaToggle } from '@/components/chat/MediaPanel'
import { StageTabs } from '@/components/chat/StageTabs'
import { useChrome } from '@/lib/chrome'
import { ShowChatListButton, ShowRailButton } from './TideChatActions'

export function MinimalChatHeader({ chat, session, title, isMobile, onBack, stage, drawer, media, side }: ChatHeaderProps) {
  const chrome = useChrome()
  return (
    <>
      <header className="flex h-12 flex-none items-center gap-2 px-3 md:px-6">
        <BackButton onBack={onBack} />
        {!chrome.sidebar && <ShowRailButton className="-ml-1.5" />}
        <ShowChatListButton className="-ml-1.5" />
        <StatusPill session={session} chatId={chat.id} variant="dot" />
        <h1 className="min-w-0 flex-1 truncate type-heading text-text-strong">{title}</h1>
        {stage && <StageTabs {...stage} className="max-sm:hidden" />}
        {media && <MediaToggle {...media} />}
        <DrawerToggle {...drawer} isMobile={isMobile} />
        {side && <SideControls {...side} />}
      </header>
      {stage && <StageTabs {...stage} className="mx-3 mb-2 sm:hidden [&>button]:flex-1" />}
    </>
  )
}
