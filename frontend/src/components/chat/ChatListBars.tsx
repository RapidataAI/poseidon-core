import { Check, ListX, MailOpen, Trash2, UserPlus, X } from 'lucide-react'
import { useUser, useUsers } from '@/api/hooks'
import type { UserSummary } from '@/api/types'
import { Avatar } from '@/components/Avatar'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'
import type { BulkChatAction } from '@/modules/types'

const BAR = 'sticky bottom-0 z-10 mt-2 flex items-center gap-0.5 rounded-lg bg-text-strong py-1 pl-3 pr-1 type-ui text-surface-app shadow-lg'
const BTN = 'rounded px-2 py-1 hover:bg-surface-app/15 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-surface-app/50'

// SelectionBar acts on every selected chat at once; each action skips the chats it can't apply to.
export function SelectionBar({
  count,
  onDone,
  onRead,
  extra = [],
  onExtra,
  onShare,
  sharedOnly = false,
  onDelete,
  onClear,
}: {
  count: number
  onDone: () => void
  onRead: () => void
  // Modules' buttons, after Read; onExtra runs one on the selection.
  extra?: BulkChatAction[]
  onExtra?: (a: BulkChatAction) => void
  onShare: (u: UserSummary) => void
  // Every selected chat is someone else's: they leave this list, and Done and Share have nothing to act on.
  sharedOnly?: boolean
  onDelete: () => void
  onClear: () => void
}) {
  const { data: users = [] } = useUsers()
  const { data: me } = useUser()
  const others = users.filter((u) => u.email.toLowerCase() !== (me?.email ?? '').toLowerCase())
  return (
    <div role="toolbar" aria-label={`${count} chats selected`} className={BAR}>
      <span className="mr-auto whitespace-nowrap font-semibold tabular-nums">{count} selected</span>
      {!sharedOnly && <IconButton label="Done" onClick={onDone}><Check size={14} strokeWidth={2.5} /></IconButton>}
      <IconButton label="Read" onClick={onRead}><MailOpen size={14} /></IconButton>
      {extra.map((a) => (
        <IconButton key={a.id} label={a.label} onClick={() => onExtra?.(a)}><a.Icon size={14} /></IconButton>
      ))}
      {!sharedOnly && (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <IconButton label="Share to view…"><UserPlus size={14} /></IconButton>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" side="top" className="max-h-64 max-w-64 overflow-y-auto">
            <DropdownMenuLabel className="type-meta font-normal text-text-faint">
              They can view and fork; anyone already editing keeps editing.
            </DropdownMenuLabel>
            {others.length === 0 ? (
              <DropdownMenuItem disabled>No teammates found</DropdownMenuItem>
            ) : (
              others.map((u) => (
                <DropdownMenuItem key={u.email} className="gap-2" onClick={() => onShare(u)}>
                  <Avatar name={u.name} email={u.email} sizePx={18} />
                  <span className="min-w-0 flex-1 truncate">{u.name || u.email}</span>
                </DropdownMenuItem>
              ))
            )}
          </DropdownMenuContent>
        </DropdownMenu>
      )}
      {sharedOnly ? (
        <IconButton label="Remove from my list" onClick={onDelete}><ListX size={14} /></IconButton>
      ) : (
        <IconButton label="Delete" className="text-status-failed" onClick={onDelete}><Trash2 size={14} /></IconButton>
      )}
      <IconButton label="Clear the selection" onClick={onClear}><X size={14} /></IconButton>
    </div>
  )
}

function IconButton({ label, className, ...rest }: { label: string } & React.ButtonHTMLAttributes<HTMLButtonElement>) {
  return <button type="button" aria-label={label} title={label} className={cn(BTN, 'px-1.5', className)} {...rest} />
}
