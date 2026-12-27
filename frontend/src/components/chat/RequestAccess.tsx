import { Check, Lock } from 'lucide-react'
import { useRequestChatAccess } from '@/api/hooks'
import { Button } from '@/components/ui/button'
import { word } from '@/lib/wording'

// RequestAccess stands in for a chat the viewer may not open: one click asks its author,
// who gets an Inbox row to share it from (and a message, where a chat module delivers one).
export function RequestAccess({ chatId }: { chatId: string }) {
  const ask = useRequestChatAccess()
  const owner = ask.data?.owner
  const ownerLabel = owner?.name || owner?.email || 'The owner'

  return (
    <div className="flex max-w-sm flex-col items-center gap-3 px-4 text-center">
      <Lock size={22} className="text-text-faint" />
      <p className="type-body text-text-muted">You don't have access to this chat.</p>
      {ask.isSuccess ? (
        <p className="flex items-center gap-1.5 type-body text-text-strong">
          <Check size={15} className="flex-none text-status-done" />
          {ask.data.status === 'granted'
            ? 'You have access now. Opening…'
            : `Request sent. ${ownerLabel} can share it from their ${word('nav.inbox')}.`}
        </p>
      ) : (
        <Button size="sm" onClick={() => ask.mutate({ chatId })} disabled={ask.isPending}>
          {ask.isPending ? 'Requesting…' : 'Request access'}
        </Button>
      )}
      {ask.isError && <p className="type-meta text-status-failed">Couldn't send the request. Try again.</p>}
    </div>
  )
}
