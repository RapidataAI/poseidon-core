import { Users } from 'lucide-react'
import { useAddChatToList, useChatShares, useUser, useUsers } from '@/api/hooks'
import type { Chat, ShareRole } from '@/api/types'
import { Avatar } from '@/components/Avatar'
import { Button } from '@/components/ui/button'
import { timeAgo } from '@/lib/format'
import { ROLE_LABEL } from '../chatRowActions'
import { describeRole, useOwnerName, useSessionControl } from './session'

// RecipientPage is what someone the chat was shared with can do in it, and what the shared session holds back.
export function RecipientPage({ chat, prompts }: { chat: Chat; prompts: boolean }) {
  const { data: me } = useUser()
  const { data: users = [] } = useUsers()
  const { data, isLoading } = useChatShares(chat.id)
  const addToList = useAddChatToList()
  const owner = users.find((u) => u.email === chat.ownerEmail)
  const ownerName = useOwnerName(chat)
  const first = ownerName.split(' ')[0]
  const mine = data?.items.find((x) => x.id === me?.id)
  const role: ShareRole = chat.viewOnly ? 'viewer' : 'collaborator'
  const domain = (chat.ownerEmail ?? '').split('@')[1] || 'your organization'
  const control = useSessionControl(chat)

  const when = mine?.sharedAt ? ` · ${timeAgo(mine.sharedAt)}` : ''
  let from: string
  const by = mine?.sharedBy
  if (mine?.via === 'posted') from = `You posted in ${first}'s thread`
  else if (by) from = `Shared with you by ${by.email === me?.email ? 'you' : by.name || by.email}${when}`
  else if (chat.visibility === 'org') from = `Open to everyone at ${domain}`
  else if (mine) from = `Shared with you by ${ownerName}${when}`
  else from = isLoading ? 'Loading…' : `${ownerName}'s chat`

  return (
    <div className="flex flex-col gap-4 px-5 pb-5 pt-4">
      <div className="flex items-center gap-3">
        <Avatar name={by?.name ?? owner?.name} email={by?.email ?? chat.ownerEmail} sizePx={32} />
        <span className="min-w-0 flex-1 truncate type-ui text-text-strong">{from}</span>
      </div>
      <div className="-mx-2 flex flex-col gap-1 border-t border-border-hairline pt-3">
        <div className="flex items-center gap-3 px-3 py-2">
          <Avatar name={me?.name} email={me?.email} sizePx={32} />
          <span className="min-w-0 flex-1">
            <span className="block type-ui font-medium text-text-strong">You {ROLE_LABEL[role].toLowerCase()}</span>
            <span className="block type-meta text-text-muted">{describeRole(role, prompts)}</span>
          </span>
        </div>
        {role === 'collaborator' && control && (
          <div className="flex items-center gap-3 px-3 py-2">
            <span className="inline-flex size-8 flex-none items-center justify-center rounded-full bg-surface-hover text-text-muted">
              <Users size={15} />
            </span>
            <span className="min-w-0 flex-1">
              <span className="block type-ui font-medium text-text-strong">Shared session</span>
              <span className="block type-meta text-text-muted">{control}.</span>
            </span>
          </div>
        )}
      </div>
      {chat.visibility === 'org' && !chat.inMyList && (
        <Button
          variant="outline"
          size="sm"
          className="w-fit"
          disabled={addToList.isPending}
          onClick={() => addToList.mutate({ chatId: chat.id })}
        >
          Add to my list
        </Button>
      )}
    </div>
  )
}
