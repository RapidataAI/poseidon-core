import { ListPlus, PanelLeftOpen } from 'lucide-react'
import type { Chat } from '@/api/types'
import { useAddChatToList } from '@/api/hooks'
import { setChrome, toggleZen, useChrome } from '@/lib/chrome'
import { cn } from '@/lib/utils'

// AddToListButton is for a chat shared with you that isn't in your list yet: with no row in the
// sidebar, the header is the only place to add it from.
export function AddToListButton({ chat }: { chat: Chat }) {
  const add = useAddChatToList()
  if (!chat.ownerEmail || chat.inMyList) return null
  return (
    <button
      type="button"
      onClick={() => add.mutate({ chatId: chat.id })}
      disabled={add.isPending}
      className="flex h-8 flex-none items-center gap-1.5 rounded-lg border border-border-hairline px-2 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong disabled:opacity-50"
    >
      <ListPlus size={14} />
      <span className="@max-[60rem]:hidden">Add to my list</span>
    </button>
  )
}

export function LeaveZenButton({ className }: { className?: string }) {
  return <FrameButton label="Leave zen mode (⌘/Ctrl + .)" onClick={toggleZen} className={className} />
}

// ShowRailButton brings the nav rail back while it alone is hidden: the rail holds the way to every
// other section, and a reader who hid the classic top bar arrives in that state.
export function ShowRailButton({ className }: { className?: string }) {
  if (useChrome().topBar) return null
  return <FrameButton label="Show the nav rail" onClick={() => setChrome('topBar', true)} className={cn('self-start', className)} />
}

// ShowChatListButton brings the chat list back once the rail is up: Minimal's list header has no hide
// button, so dragging its sash shut is the only way it closes, and this is the way back.
export function ShowChatListButton({ className }: { className?: string }) {
  const chrome = useChrome()
  if (!chrome.topBar || chrome.sidebar) return null
  return <FrameButton label="Show chats (⌘/Ctrl + \)" onClick={() => setChrome('sidebar', true)} className={cn('self-start', className)} />
}

function FrameButton({ label, onClick, className }: { label: string; onClick: () => void; className?: string }) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={label}
      title={label}
      className={cn(
        'hidden size-7 flex-none items-center justify-center rounded-md border border-border-hairline text-text-muted hover:text-text-strong md:flex',
        className,
      )}
    >
      <PanelLeftOpen size={15} />
    </button>
  )
}
