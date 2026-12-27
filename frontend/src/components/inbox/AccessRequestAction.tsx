import { useDeclineChatAccess, useShareChat } from '@/api/hooks'
import type { InboxRowActionProps } from '@/modules/types'

// AccessRequestAction shares the chat with whoever asked, or declines, from the Inbox row.
export function AccessRequestAction({ item, viewingSelf, children }: InboxRowActionProps) {
  const share = useShareChat()
  const decline = useDeclineChatAccess()
  const chatId = item.chatId
  const email = item.author
  const userId = item.authorId
  if (!viewingSelf || !chatId || !userId) return children()
  const mine = (v?: { chatId: string; userId: string }) => v?.chatId === chatId && v.userId === userId
  return children(
    {
      onClick: () => share.mutateAsync({ chatId, userId }),
      pending: share.isPending && mine(share.variables),
      title: `Let ${email} view and fork this chat; to let them edit, open Share in the chat`,
      label: 'Share',
    },
    {
      onClick: () => decline.mutateAsync({ chatId, userId }),
      pending: decline.isPending && mine(decline.variables),
      title: 'Decline: the request leaves your inbox and the chat stays private',
      label: 'Decline',
    },
  )
}
