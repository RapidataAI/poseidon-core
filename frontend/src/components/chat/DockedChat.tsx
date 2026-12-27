import { useRef, useState, type ReactNode } from 'react'
import { ArrowUp, X } from 'lucide-react'
import { ApiError } from '@/api/client'
import { ChatConversation } from '@/components/chat/ChatConversation'
import { useResolvedChat } from '@/components/chat/useResolvedChat'
import { useAutoGrow } from '@/lib/useAutoGrow'
import { cn } from '@/lib/utils'

// DockedChat is a "chat with this page" panel docked beside a module's page: the linked chat once
// there is one, else `start` (a ChatStarter the caller mounts with its own start mutation).
export function DockedChat({
  title,
  closeLabel = 'Close side chat',
  onClose,
  chatId,
  loading,
  start,
  linkedHeader,
  goneMessage,
}: {
  title: string
  closeLabel?: string
  onClose: () => void
  chatId?: string
  // The page's chat id is still being looked up.
  loading?: boolean
  start: ReactNode
  // A bar drawn above the linked conversation.
  linkedHeader?: ReactNode
  // Shown instead of `start` when the linked chat no longer resolves.
  goneMessage?: string
}) {
  const shell = (children: ReactNode) => (
    <DockedShell title={title} closeLabel={closeLabel} onClose={onClose}>
      {children}
    </DockedShell>
  )
  if (loading) return shell(<PanelMessage>Loading…</PanelMessage>)
  if (!chatId) return shell(start)
  return (
    <LinkedChat
      chatId={chatId}
      onClose={onClose}
      header={linkedHeader}
      unresolved={(resolving) =>
        shell(resolving ? <PanelMessage>Loading…</PanelMessage> : goneMessage ? <PanelMessage>{goneMessage}</PanelMessage> : start)
      }
    />
  )
}

function LinkedChat({
  chatId,
  onClose,
  header,
  unresolved,
}: {
  chatId: string
  onClose: () => void
  header?: ReactNode
  unresolved: (resolving: boolean) => ReactNode
}) {
  const { chat, session, gone, loading } = useResolvedChat(chatId)
  if (!chat) return unresolved(loading)
  const conversation = <ChatConversation key={chat.id} chat={chat} session={session} gone={gone} sidePane onCloseSide={onClose} />
  if (!header) return conversation
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      {header}
      {conversation}
    </div>
  )
}

function DockedShell({ title, closeLabel, onClose, children }: { title: string; closeLabel: string; onClose: () => void; children: ReactNode }) {
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      <header className="flex h-14 flex-none items-center gap-2 border-b border-border-hairline px-3">
        <h2 className="min-w-0 flex-1 truncate type-heading text-text-strong">{title}</h2>
        <button
          onClick={onClose}
          aria-label={closeLabel}
          className="rounded-md p-2 text-text-muted hover:bg-surface-hover hover:text-text-strong"
        >
          <X size={16} />
        </button>
      </header>
      {children}
    </div>
  )
}

function PanelMessage({ children }: { children: ReactNode }) {
  return <p className="py-16 text-center type-body text-text-faint">{children}</p>
}

// ChatStarter is the composer that starts a docked chat; mount it where the panel shows it, so its
// text and its caller's start mutation reset each time the panel comes back to it.
export function ChatStarter({
  intro,
  placeholder,
  inputLabel,
  pending,
  error,
  onSend,
  credentialHint,
  initialText = '',
  focus,
  scroll,
  beforeComposer,
  composerTop,
}: {
  intro: string
  placeholder: string
  inputLabel: string
  pending: boolean
  error: Error | null
  // Called with the trimmed text.
  onSend: (prompt: string) => void
  // Shown when the start is refused for a missing agent credential.
  credentialHint: string
  // Only text the viewer wrote or picked themselves: Enter sends it to an agent as theirs.
  initialText?: string
  focus?: boolean
  // Scroll the body when it outgrows a short panel.
  scroll?: boolean
  // Between the intro and the composer.
  beforeComposer?: ReactNode
  // Inside the composer, above the text.
  composerTop?: ReactNode
}) {
  const [text, setText] = useState(initialText)
  const ref = useRef<HTMLTextAreaElement>(null)
  useAutoGrow(ref, text)
  const canSend = !!text.trim() && !pending

  function send() {
    if (canSend) onSend(text.trim())
  }

  const errText = error instanceof ApiError && error.missingCredentials ? credentialHint : error?.message

  return (
    <div className={cn('flex min-h-0 flex-1 flex-col justify-end gap-3 p-4', scroll && 'scroll overflow-y-auto')}>
      <p className="type-body text-text-muted">{pending ? 'Starting your vessel…' : intro}</p>
      {beforeComposer}
      <div className="rounded-xl border border-border-hairline bg-surface-inset">
        {composerTop}
        <textarea
          ref={ref}
          value={text}
          autoFocus={focus}
          disabled={pending}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing || e.keyCode === 229) return
            if (e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault()
              send()
            }
          }}
          rows={3}
          aria-label={inputLabel}
          placeholder={placeholder}
          className="max-h-[min(320px,40vh)] min-h-[4.5rem] w-full resize-none bg-transparent px-3 pb-1 pt-3 type-body text-text-strong placeholder:text-text-faint focus:outline-none"
        />
        <div className="flex justify-end px-2 pb-2">
          <button
            onClick={send}
            disabled={!canSend}
            aria-label="Start chat"
            className="flex size-8 items-center justify-center rounded-full bg-primary text-primary-foreground disabled:opacity-40"
          >
            <ArrowUp size={16} />
          </button>
        </div>
      </div>
      {errText && <p className="type-meta text-status-failed">{errText}</p>}
    </div>
  )
}
