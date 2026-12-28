import { ArchiveRestore, GitFork } from 'lucide-react'
import { useNavigate } from 'react-router-dom'
import type { Chat } from '@/api/types'
import { timeAgo } from '@/lib/format'
import type { ChatHostGone } from '@/lib/chat'
import type { ChatSlotProps } from '@/modules/types'
import { word } from '@/lib/wording'
import { restoreLabel, useRestorable, useRestoreChat } from './api'
import type { TranscriptStatus } from './types'

function archivedAgo(updatedAt?: string): string {
  const ago = updatedAt ? timeAgo(updatedAt) : ''
  return !ago ? '' : ago === 'just now' ? ' just now' : ` ${ago} ago`
}

const FROM_MESSAGES = 'Its agent’s own record is lost, so the new agent reads the messages here, not its tool calls or files.'

function restoreOffer(status: TranscriptStatus, chat: Chat, gone?: ChatHostGone): string {
  if (status.fromMessages) {
    return `${chat.ownerEmail ? 'Fork it' : word('restore.verb')} into a new chat of your own. ${FROM_MESSAGES}`
  }
  return gone === 'reaped' && !chat.ownerEmail
    ? `${word('restore.here')}: its agent comes back remembering everything said, up to its last finished turn, with its fleet and PRs.`
    : `${chat.ownerEmail ? 'Fork it' : word('restore.verb')} into a new chat of your own whose agent remembers everything said here, up to its last finished turn.`
}

function RestoreButton({ chat, className }: { chat: Chat; className: string }) {
  const restore = useRestoreChat()
  const navigate = useNavigate()
  const Icon = chat.ownerEmail ? GitFork : ArchiveRestore
  return (
    <>
      <button
        type="button"
        disabled={restore.isPending}
        onClick={() => restore.mutate(chat.id, { onSuccess: (r) => navigate(`/chat/${encodeURIComponent(r.vessel)}`) })}
        className={className}
      >
        <Icon size={14} /> {restore.isPending ? 'Starting…' : restoreLabel(chat)}
      </button>
      {restore.error && <p className="mt-1 type-meta text-status-failed">{restore.error.message}</p>}
    </>
  )
}

// RestoreChatCard offers a chat whose host is gone, or one the viewer may only read, a new vessel
// of their own that resumes its conversation.
export function RestoreChatCard({ chat, gone }: ChatSlotProps) {
  const status = useRestorable(chat, gone)
  if (!status || (!gone && !chat.viewOnly)) return null
  const Icon = gone ? ArchiveRestore : GitFork
  return (
    <div className="mx-auto flex w-full max-w-[90%] flex-wrap items-center gap-3 rounded-xl border border-border-hairline bg-surface-card p-3.5 max-sm:max-w-none">
      <Icon size={18} className="flex-none text-text-muted" />
      <div className="min-w-0 flex-1 type-ui text-text-muted">
        <div className="font-medium text-text-strong">
          {gone ? `This conversation was archived${archivedAgo(status.snapshot?.updatedAt)}.` : 'You can view this chat.'}
        </div>
        {restoreOffer(status, chat, gone)} Its workspace (repos, uncommitted work) starts empty.
      </div>
      <div className="flex-none">
        <RestoreButton
          chat={chat}
          className="flex items-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 type-ui font-medium text-white hover:opacity-90 disabled:opacity-50"
        />
      </div>
    </div>
  )
}

// RestoreChatSection is the same offer in the chat's details panel, for every chat it applies to.
export function RestoreChatSection({ chat, gone }: ChatSlotProps) {
  const status = useRestorable(chat, gone)
  if (!status) return null
  return (
    <section className="space-y-2 type-meta text-text-muted">
      <p>
        {gone ? `Conversation archived${archivedAgo(status.snapshot?.updatedAt)}. ` : ''}
        {chat.ownerEmail ? 'Forking' : word('restore.doing')} starts a new chat of your own that remembers it; the workspace starts empty.
        {status.fromMessages ? ` ${FROM_MESSAGES}` : ''}
      </p>
      <RestoreButton
        chat={chat}
        className="flex w-full items-center justify-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 type-ui font-medium text-white hover:opacity-90 disabled:opacity-50"
      />
    </section>
  )
}
