import type { ReactNode } from 'react'
import { ArrowLeft, ChevronRight, Globe, Link2, Loader2, Lock, Users } from 'lucide-react'
import { useChat, useChatRows, useSession, useSharedPolicy } from '@/api/hooks'
import type { Chat, ShareRecipient } from '@/api/types'
import { Avatar } from '@/components/Avatar'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { Sheet, SheetContent } from '@/components/ui/sheet'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { chatRouteId } from '@/lib/chat'
import { flash } from '@/lib/keymap'
import { isOwnChat } from '@/lib/sessions'
import { closeShareDialog, openShareDialog, setSharePage, useShareDialogChatId, useSharePage, type SharePage } from '@/lib/shareDialog'
import { useMediaQuery } from '@/lib/useMediaQuery'
import { cn } from '@/lib/utils'
import { displayName, promptsHere, useChatPeople } from '../chatRowActions'
import { AccessPage } from './AccessPage'
import { RecipientPage } from './RecipientPage'
import { SessionPage } from './SessionPage'
import { count, describeSession, PHONE, useOwnerName, useSessionControl } from './session'

// ShareAvatars is who a chat is shared with, three faces and a count, a globe first when its org may view.
export function ShareAvatars({ people, org, size = 20 }: { people: ShareRecipient[]; org: boolean; size?: number }) {
  if (people.length === 0 && !org) return null
  const names = people.map((p) => p.name || p.email)
  const label = [org ? 'Everyone in your organization' : '', ...names].filter(Boolean).join(', ')
  return (
    <span className="flex flex-none items-center -space-x-1.5" aria-label={`Shared with ${label}`} title={label}>
      {org && (
        <span
          className="inline-flex flex-none items-center justify-center rounded-full bg-surface-hover text-text-muted ring-2 ring-surface-panel"
          style={{ width: size, height: size }}
        >
          <Globe size={Math.round(size * 0.6)} />
        </span>
      )}
      {people.slice(0, 3).map((p) => (
        <Avatar key={p.id} name={p.name} email={p.email} sizePx={size} className="ring-2 ring-surface-panel" />
      ))}
      {people.length > 3 && (
        <span
          className="inline-flex flex-none items-center justify-center rounded-full bg-surface-hover type-meta text-text-muted ring-2 ring-surface-panel"
          style={{ minWidth: size, height: size }}
        >
          +{people.length - 3}
        </span>
      )}
    </span>
  )
}

// ShareDialogHost draws the one Share dialog wherever openShareDialog asked for it.
export function ShareDialogHost() {
  return <ShareDialog chatId={useShareDialogChatId()} page={useSharePage()} />
}

// The undo toast sits above the dialog: pressing Undo there must not close it.
const keepOpenForToast = (e: Event) => {
  if ((e.target as Element | null)?.closest?.('[data-undo-toast]')) e.preventDefault()
}

// focusShareStart starts on the invite field on a desktop; otherwise on the dialog itself, so no keyboard rises
// over the sheet and no tooltip opens on Copy link.
const focusShareStart = (phone: boolean) => (e: Event) => {
  e.preventDefault()
  const field = phone ? null : document.querySelector<HTMLInputElement>('[data-share-field]')
  if (field) field.focus()
  else (e.currentTarget as HTMLElement | null)?.focus()
}

// ShareDialog has two pages, Access (the chat) and Session (shared mode and its limits); a bottom sheet on phones.
function ShareDialog({ chatId, page }: { chatId: string | null; page: SharePage }) {
  const phone = useMediaQuery(PHONE)
  const open = !!chatId
  const onOpenChange = (o: boolean) => !o && closeShareDialog()
  if (phone) {
    return (
      <Sheet open={open} onOpenChange={onOpenChange}>
        {chatId && (
          <SheetContent
            side="bottom"
            className="max-h-[92dvh] gap-0 pb-[env(safe-area-inset-bottom)]"
            onOpenAutoFocus={focusShareStart(true)}
            onInteractOutside={keepOpenForToast}
          >
            <ShareBody key={chatId} chatId={chatId} page={page} phone />
          </SheetContent>
        )}
      </Sheet>
    )
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {chatId && (
        <DialogContent
          className="flex max-h-[min(88dvh,46rem)] flex-col gap-0 overflow-hidden border-border-hairline bg-surface-panel p-0 sm:max-w-md"
          onOpenAutoFocus={focusShareStart(false)}
          onInteractOutside={keepOpenForToast}
        >
          <ShareBody key={chatId} chatId={chatId} page={page} phone={false} />
        </DialogContent>
      )}
    </Dialog>
  )
}

function ShareBody({ chatId, page, phone }: { chatId: string; page: SharePage; phone: boolean }) {
  const row = useChatRows().find((c) => c.id === chatId)
  const { data: fetched, error } = useChat(chatId)
  const chat = fetched ?? row
  if (!chat) {
    return (
      <Frame phone={phone} header={<Heading title="Share chat" />}>
        {error ? (
          <p role="alert" className="px-5 py-5 type-ui text-status-failed">
            Couldn't load this chat.
          </p>
        ) : (
          <div className="flex items-center gap-2 px-5 py-5 type-ui text-text-muted">
            <Loader2 size={14} className="animate-spin" aria-hidden /> Loading…
          </div>
        )}
      </Frame>
    )
  }
  return chat.ownerEmail ? (
    <RecipientShare chat={chat} phone={phone} />
  ) : (
    <OwnerShare chat={chat} page={page} phone={phone} />
  )
}

function useChatTitle(chat: Chat) {
  const { data: session } = useSession(chat.vessel)
  return chat.title || (isOwnChat(chat, session) ? session?.summary : undefined) || chat.preview || chat.vessel || 'Untitled chat'
}

function OwnerShare({ chat, page, phone }: { chat: Chat; page: SharePage; phone: boolean }) {
  const title = useChatTitle(chat)
  const people = useChatPeople(chat)
  const vessel = people.vessel
  const policy = useSharedPolicy(vessel?.name, !!vessel)
  const managed = useManagedChat(chat, people.inheritsFrom?.id)
  const onSession = page === 'session' && !!vessel && !people.isLoading
  const header = onSession ? (
    <div className="flex min-w-0 items-center gap-2">
      <Button variant="ghost" size="icon-sm" className="-ml-2 flex-none" aria-label="Back to Access" onClick={() => setSharePage('access')}>
        <ArrowLeft />
      </Button>
      <div className="min-w-0">
        <DialogTitle className="type-title text-text-strong">Session</DialogTitle>
        <DialogDescription className="truncate type-code text-text-muted">{vessel.name}</DialogDescription>
      </div>
    </div>
  ) : (
    <Heading title="Share chat" subtitle={title} action={<CopyLink chat={chat} />} />
  )
  return (
    <Frame phone={phone} header={header}>
      <div key={onSession ? 'session' : 'access'} className={cn('animate-in fade-in-0 duration-200', onSession ? 'slide-in-from-right-6' : 'slide-in-from-left-6')}>
        {onSession ? (
          <SessionPage people={people} policy={policy} onClose={closeShareDialog} />
        ) : managed.error ? (
          <p role="alert" className="px-5 py-5 type-ui text-status-failed">
            Couldn't load who has access to this chat.
          </p>
        ) : (
          <AccessPage
            people={people}
            policy={policy}
            prompts={managed.chat && promptsHere(managed.chat)}
            onSession={() => setSharePage('session')}
          />
        )}
      </div>
    </Frame>
  )
}

// useManagedChat is the chat whose people the dialog edits: an inheriting chat's ancestor, else the chat itself.
function useManagedChat(chat: Chat, ancestorId: string | undefined): { chat?: Chat; error: boolean } {
  const row = useChatRows().find((c) => c.id === ancestorId)
  const { data: fetched, error } = useChat(ancestorId)
  if (!ancestorId) return { chat, error: false }
  return { chat: fetched ?? row, error: !!error && !row }
}

function RecipientShare({ chat, phone }: { chat: Chat; phone: boolean }) {
  const title = useChatTitle(chat)
  const ownerName = useOwnerName(chat)
  return (
    <Frame phone={phone} header={<Heading title={`${ownerName.split(' ')[0]}'s chat`} subtitle={title} action={<CopyLink chat={chat} />} />}>
      <RecipientPage chat={chat} prompts={promptsHere(chat)} />
    </Frame>
  )
}

function Heading({ title, subtitle, action }: { title: string; subtitle?: string; action?: ReactNode }) {
  return (
    <div className="flex min-w-0 items-start gap-3">
      <div className="min-w-0 flex-1">
        <DialogTitle className="type-title text-text-strong">{title}</DialogTitle>
        <DialogDescription className={cn('truncate type-meta text-text-muted', !subtitle && 'sr-only')}>
          {subtitle || 'Who can open this chat and what they can do'}
        </DialogDescription>
      </div>
      {action}
    </div>
  )
}

function CopyLink({ chat }: { chat: Chat }) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          variant="ghost"
          size="sm"
          className="flex-none text-text-muted hover:text-text-strong"
          onClick={() => {
            const url = `${window.location.origin}/chat/${chatRouteId(chat)}`
            void navigator.clipboard?.writeText(url).then(() => flash('Copied the link to this chat'))
          }}
        >
          <Link2 /> Copy link
        </Button>
      </TooltipTrigger>
      <TooltipContent>Works for people with access</TooltipContent>
    </Tooltip>
  )
}

// Frame is the dialog's chrome: a fixed header, a scrolling page and, as a bottom sheet, a sticky Done.
function Frame({ phone, header, children }: { phone: boolean; header: ReactNode; children: ReactNode }) {
  return (
    <>
      <div className="flex-none border-b border-border-hairline py-4 pl-5 pr-12">{header}</div>
      <div className="min-h-0 flex-1 overflow-y-auto">{children}</div>
      {phone && (
        <div className="flex-none border-t border-border-hairline px-5 py-3">
          <Button className="w-full" onClick={closeShareDialog}>
            Done
          </Button>
        </div>
      )}
    </>
  )
}

const LINE = 'mt-2 flex w-full items-center gap-2 rounded-md px-2 py-1.5 -mx-2 text-left type-meta text-text-muted'

// SessionLine is the details pane's line under Access; the author's opens the Share dialog on its Session page.
export function SessionLine({ chat }: { chat: Chat }) {
  return chat.ownerEmail ? <RecipientSessionLine chat={chat} /> : <AuthorSessionLine chat={chat} />
}

function AuthorSessionLine({ chat }: { chat: Chat }) {
  const people = useChatPeople(chat)
  const policy = useSharedPolicy(people.vessel?.name, !!people.vessel)
  const state = describeSession(people, policy)
  let text: string
  switch (state.kind) {
    case 'shared':
      text = `Shared session · ${count(state.off.length, 'capability', 'capabilities')} off`
      break
    case 'private':
      text = 'Private session'
      break
    case 'pending':
      text = 'Becoming shared · Undo in Share'
      break
    case 'loading':
    case 'error':
      text = people.vessel?.shared ? 'Shared session' : 'Private session'
      break
    case 'host':
      return (
        <div className={LINE}>
          <Users size={13} className="flex-none" />
          <span className="min-w-0 flex-1 truncate">Runs on {displayName(state.host)}'s session</span>
        </div>
      )
    default:
      return null
  }
  return (
    <button type="button" onClick={() => openShareDialog(chat.id, 'session')} className={cn(LINE, 'hover:bg-surface-hover hover:text-text-strong')}>
      <span className="flex-none">{people.vessel?.shared || state.kind === 'pending' ? <Users size={13} /> : <Lock size={13} />}</span>
      <span className={cn('min-w-0 flex-1 truncate', state.kind === 'pending' && 'text-primary')}>{text}</span>
      <ChevronRight size={13} className="flex-none text-text-faint" />
    </button>
  )
}

function RecipientSessionLine({ chat }: { chat: Chat }) {
  const control = useSessionControl(chat)
  if (chat.viewOnly || !control) return null
  return (
    <div className={LINE}>
      <Users size={13} className="flex-none" />
      <span className="min-w-0 flex-1 truncate">Shared session · {control}</span>
    </div>
  )
}
