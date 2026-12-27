import { Copy, Pencil, Send } from 'lucide-react'
import { useResendUndelivered } from '@/api/hooks'
import { Button } from '@/components/ui/button'
import { chatTarget } from '@/lib/chat'
import { flash } from '@/lib/keymap'

export function UndeliveredCard({
  vessel,
  chat,
  prompt,
  onEdit,
}: {
  vessel: string
  chat: { id: string; sessionKey?: string }
  prompt: string
  onEdit: (text: string) => void
}) {
  const resend = useResendUndelivered()
  const done = resend.isSuccess
  return (
    <div className="mx-auto w-full max-w-[80%] rounded-xl border border-status-waiting/30 bg-status-waiting/5 p-4 max-sm:max-w-full">
      <div className="mb-2 flex items-center gap-2 type-label text-status-waiting">
        <span className="size-2 animate-pulse rounded-full bg-status-waiting" />
        Not delivered — the agent never got this message
      </div>
      <div className="scroll max-h-72 overflow-y-auto whitespace-pre-wrap break-words rounded-lg border border-border-hairline bg-surface-card px-4 py-3 type-body text-text-strong">
        {prompt}
      </div>
      <div className="mt-3 flex flex-wrap items-center gap-2">
        <Button size="sm" disabled={resend.isPending || done} onClick={() => resend.mutate({ vessel, ...chatTarget(chat) })}>
          <Send />
          {done ? 'Resent' : resend.isPending ? 'Resending…' : 'Resend'}
        </Button>
        <Button size="sm" variant="outline" onClick={() => onEdit(prompt)}>
          <Pencil />
          Edit
        </Button>
        <Button
          size="sm"
          variant="ghost"
          onClick={() => void navigator.clipboard?.writeText(prompt).then(() => flash('Copied the message'))}
        >
          <Copy />
          Copy
        </Button>
        {resend.isError && <span className="type-meta text-status-failed">Couldn’t resend — try again.</span>}
      </div>
    </div>
  )
}
