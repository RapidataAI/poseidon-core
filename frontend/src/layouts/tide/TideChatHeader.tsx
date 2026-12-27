import { FolderGit2 } from 'lucide-react'
import { BackButton, DrawerToggle, SideControls, StatusPill, type ChatHeaderProps } from '@/components/chat/ChatHeader'
import { MediaToggle } from '@/components/chat/MediaPanel'
import { StageTabs } from '@/components/chat/StageTabs'
import { RetitleButton } from '@/components/chat/RetitleButton'
import { useChrome } from '@/lib/chrome'
import { chatSlot } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { SMALL_WINDOW, useMediaQuery } from '@/lib/useMediaQuery'
import { AddToListButton, LeaveZenButton } from './TideChatActions'

export function TideChatHeader({
  chat,
  session,
  sessionKey,
  title,
  canRetitle,
  isMobile,
  onBack,
  stage,
  drawer,
  media,
  side,
}: ChatHeaderProps) {
  const crumbs = chatSlot('ChatHeaderItem')
  const chrome = useChrome()
  const where = session?.name ?? chat.vessel
  const small = useMediaQuery(SMALL_WINDOW)
  const heading = (
    <div className="flex min-w-0 items-center gap-1">
      <h1 className="min-w-0 truncate type-ui font-medium text-text-strong">{title}</h1>
      {canRetitle && <RetitleButton chatId={chat.id} title={title} />}
    </div>
  )

  return (
    <div className="flex-none border-b border-border-hairline">
      <div className="@container flex h-12 items-center gap-2 px-3 md:px-5">
        <BackButton onBack={onBack} />
        {!chrome.topBar && !chrome.sidebar && <LeaveZenButton className="-ml-1.5" />}
        {heading}
        {small ? null : crumbs.length > 0 ? (
          <span className="flex min-w-0 shrink-[2] items-center gap-1.5 overflow-hidden @max-2xl:hidden">
            {crumbs.map(({ id, Component }) => (
              <SlotBoundary key={id} moduleId={id} slot="ChatHeaderItem" resetKey={chat.id}>
                <Component chat={chat} session={session} sessionKey={sessionKey} />
              </SlotBoundary>
            ))}
          </span>
        ) : (
          where && (
            <span className="flex min-w-0 shrink-[2] items-center gap-1.5 type-code text-text-faint @max-2xl:hidden">
              <FolderGit2 size={14} className="flex-none" />
              <span className="truncate">{where}</span>
            </span>
          )
        )}
        <StatusPill session={session} chatId={chat.id} waitingOn={chat.waitingOn} variant="pill" />
        <span className="flex-1" />
        {stage && <StageTabs {...stage} className="max-sm:hidden" />}
        <AddToListButton chat={chat} />
        {media && <MediaToggle {...media} />}
        <DrawerToggle {...drawer} isMobile={isMobile} />
        {side && <SideControls {...side} />}
      </div>
      {stage && <StageTabs {...stage} className="mx-3 mb-2 sm:hidden [&>button]:flex-1" />}
    </div>
  )
}
