import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { CornerLeftUp, GitBranch } from 'lucide-react'
import type { Chat } from '@/api/types'
import { useChatRows } from '@/api/hooks'
import { chatRouteId } from '@/lib/chat'
import { chatLineage } from '@/lib/lineage'
import { WORK_STATE_META } from '@/lib/sessions'
import { cn } from '@/lib/utils'

// ChatLineage is a chat's family on one row: the chat it came from, then the subtasks and forks
// it spawned. A layout's header places it; it renders nothing for a chat with no family.
export function ChatLineage({ chat, className }: { chat: Chat; className?: string }) {
  const navigate = useNavigate()
  const chats = useChatRows()
  const { parent, forks, subtasks } = useMemo(() => chatLineage(chat, chats), [chat, chats])
  if (!parent && forks.length === 0 && subtasks.length === 0) return null
  return (
    <div
      data-part="chat-lineage"
      className={cn(
        'scroll flex min-w-0 items-center gap-x-4 gap-y-1.5 overflow-x-auto type-ui text-text-muted md:max-h-[4.25rem] md:flex-wrap md:overflow-y-auto',
        className,
      )}
    >
      {parent && (
        <span className="flex min-w-0 items-center gap-1.5">
          {parent.kind === 'fork' ? (
            <GitBranch size={13} className="flex-none text-text-faint" />
          ) : (
            <CornerLeftUp size={13} className="flex-none text-text-faint" />
          )}
          <span className="flex-none">{parent.kind === 'fork' ? 'Forked from' : 'In the fleet of'}</span>
          <button
            onClick={() => navigate(`/chat/${chatRouteId(parent.chat)}`)}
            className="min-w-0 truncate font-medium text-text-body underline-offset-2 hover:text-text-strong hover:underline"
          >
            {parent.chat.title || parent.chat.preview || parent.chat.vessel}
          </button>
          {parent.kind === 'fork' && <span className="flex-none text-text-faint">· same session</span>}
        </span>
      )}
      {subtasks.length > 0 && <ChildChips label="Fleet" kids={subtasks} />}
      {forks.length > 0 && <ChildChips label="Forks" kids={forks} />}
    </div>
  )
}

function ChildChips({ label, kids }: { label: string; kids: Chat[] }) {
  const navigate = useNavigate()
  return (
    <span className="flex flex-none items-center gap-1.5">
      <span className="mr-0.5 flex-none type-label text-text-faint">{label}</span>
      {kids.map((k) => {
        const meta = k.workState ? WORK_STATE_META[k.workState] : undefined
        return (
          <button
            key={k.id}
            onClick={() => navigate(`/chat/${chatRouteId(k)}`)}
            title={meta ? `${k.title || k.vessel} · ${meta.label}` : k.title || k.vessel}
            className="inline-flex max-w-[200px] flex-none items-center gap-1.5 rounded-full border border-border-hairline bg-surface-card px-2.5 py-1 type-ui text-text-body hover:border-border-strong hover:text-text-strong"
          >
            <span
              className="size-2 flex-none rounded-full"
              style={{ background: meta?.colorVar ?? 'var(--status-sleeping)' }}
            />
            <span className="truncate">{k.title || k.vessel || 'subchat'}</span>
          </button>
        )
      })}
    </span>
  )
}
