import type { ReactNode } from 'react'
import { ChevronRight, Globe, Loader2, Lock } from 'lucide-react'
import type { ShareRecipient } from '@/api/types'
import { Avatar } from '@/components/Avatar'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { useHoldWhileLooking, useInlineUndo } from '@/lib/pendingAction'
import { openShareDialog } from '@/lib/shareDialog'
import { cn } from '@/lib/utils'
import { displayName, ROLE_LABEL, SHARE_EDIT, SHARE_REMOVE, sharedNote, shareKey, type ChatPeople } from '../chatRowActions'
import { AddPeople } from './AddPeople'
import { RoleMenu } from './RoleMenu'
import { count, describeSession, type SharedPolicyState } from './session'
import { SessionRow } from './SessionRow'

export function AccessPage({
  people,
  policy,
  prompts,
  onSession,
}: {
  people: ChatPeople
  policy: SharedPolicyState
  // Undefined until the chat that manages access, an inheriting chat's ancestor, has loaded.
  prompts: boolean | undefined
  onSession: () => void
}) {
  const from = people.inheritsFrom
  if (people.error) {
    return (
      <p role="alert" className="px-5 py-5 type-ui text-status-failed">
        Couldn't load who has access to this chat.
      </p>
    )
  }
  if (people.isLoading || prompts === undefined) {
    return (
      <div className="flex items-center gap-2 px-5 py-5 type-ui text-text-muted">
        <Loader2 size={14} className="animate-spin" aria-hidden />
        Loading who has access…
      </div>
    )
  }
  const state = describeSession(people, policy)
  return (
    <div className="flex flex-col gap-4 px-5 pb-5 pt-4">
      {from && (
        <button
          type="button"
          onClick={() => openShareDialog(from.id)}
          className="flex items-center gap-2 rounded-lg bg-surface-inset px-3 py-2 text-left hover:bg-surface-hover"
        >
          <span className="min-w-0 flex-1">
            <span className="block truncate type-ui text-text-body">
              Access is managed on <span className="font-medium text-text-strong">{from.title}</span>
            </span>
            <span className="block type-meta text-text-muted">Changes here apply to it and the chats below it.</span>
          </span>
          <ChevronRight size={15} className="flex-none text-text-faint" />
        </button>
      )}
      <AddPeople people={people} prompts={prompts} />
      <PeopleList people={people} prompts={prompts} onSession={onSession} />
      {!!people.vessel?.childVessels && (
        <p className="-mt-2 type-meta text-text-muted">
          Adding, changing or removing people here also applies to its {count(people.vessel.childVessels, 'child session')}.
        </p>
      )}
      <div className="-mx-2 flex flex-col gap-1 border-t border-border-hairline pt-3">
        <GeneralAccess people={people} />
        <SessionRow state={state} people={people} onOpen={onSession} onRetry={() => void policy.refetch()} />
      </div>
    </div>
  )
}

function PeopleList({ people, prompts, onSession }: { people: ChatPeople; prompts: boolean; onSession: () => void }) {
  const host = people.hostOwner
  const rows = people.shares.filter((s) => !(host && s.id === host.id))
  if (!host && rows.length === 0) {
    const others = people.vesselPeople.length
    if (others > 0 && people.vessel) {
      return (
        <button type="button" onClick={onSession} className="flex w-fit items-center gap-1 type-meta text-text-muted hover:text-text-strong">
          {count(others, 'person', 'people')} {others === 1 ? 'edits' : 'edit'} this session through other chats
          <ChevronRight size={13} />
        </button>
      )
    }
    if (people.visibility === 'org') return null
    return (
      <div className="flex items-center gap-3 py-0.5">
        <Avatar name={people.me?.name} email={people.me?.email} sizePx={32} />
        <span className="min-w-0 flex-1">
          <span className="block type-ui text-text-strong">Only you</span>
          <span className="block type-meta text-text-muted">Nobody else can open this chat yet.</span>
        </span>
      </div>
    )
  }
  return (
    <ul aria-label="People with access" className="-my-1 flex flex-col">
      {host && (
        <li className="flex items-center gap-3 py-1.5">
          <Avatar name={host.name} email={host.email} sizePx={32} />
          <span className="min-w-0 flex-1">
            <span className="block truncate type-ui text-text-strong">{displayName(host)}</span>
            <span className="block truncate type-meta text-text-muted">
              Runs this session
            </span>
          </span>
          <span className="flex-none px-2 type-ui text-text-faint">{ROLE_LABEL.collaborator}</span>
        </li>
      )}
      {rows.map((p) => (
        <PersonRow key={p.id} person={p} people={people} prompts={prompts} />
      ))}
    </ul>
  )
}

function PersonRow({ person, people, prompts }: { person: ShareRecipient; people: ChatPeople; prompts: boolean }) {
  const pending = people.pendingOf(person)
  const name = displayName(person)
  const role = pending === 'edit' ? 'collaborator' : person.role
  const removed = pending === 'remove'
  const undo = pending && people.canUndo(person) && (
    <button
      type="button"
      onClick={() => people.cancel(person)}
      className="flex-none rounded-md px-2 py-1 type-ui font-semibold text-primary hover:bg-surface-hover"
    >
      Undo
    </button>
  )
  const note = removed
    ? 'Removed'
    : pending === 'edit'
      ? 'Editor in a few seconds'
      : person.via === 'posted'
        ? 'Can edit because they posted here'
        : capitalize(sharedNote(person, people.me?.email)) || person.email
  const row = (
    <>
      <Avatar name={person.name} email={person.email} sizePx={32} className={cn(removed && 'opacity-40')} />
      <span className="min-w-0 flex-1">
        <span className={cn('block truncate type-ui text-text-strong', removed && 'text-text-faint line-through')}>{name}</span>
        <span className={cn('block truncate type-meta', pending === 'edit' ? 'text-primary' : 'text-text-muted')}>{note}</span>
      </span>
      {undo}
      {removed ? null : person.via === 'posted' ? (
        <span className="flex-none px-2 py-1 type-ui text-text-faint">{ROLE_LABEL.collaborator}</span>
      ) : (
        <RoleMenu
          role={role}
          prompts={prompts}
          label={`Access for ${name}`}
          onRole={(r) => people.setRole(person, r)}
          onRemove={() => people.remove(person)}
        />
      )}
    </>
  )
  if (!pending) return <li className="flex items-center gap-3 py-1.5">{row}</li>
  return (
    <PendingItem kind={pending === 'remove' ? SHARE_REMOVE : SHARE_EDIT} id={undo ? shareKey(people.chatId, person.id) : undefined}>
      {row}
    </PendingItem>
  )
}

// PendingItem is a row inside its undo window: it holds every window while looked at, and claims its Undo from the toast.
function PendingItem({ kind, id, children }: { kind: string; id?: string; children: ReactNode }) {
  const hold = useHoldWhileLooking()
  useInlineUndo(kind, id ? [id] : [])
  return (
    <li className="flex items-center gap-3 py-1.5" data-pending={kind === SHARE_REMOVE ? 'remove' : 'edit'} {...hold}>
      {children}
    </li>
  )
}

const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)

function GeneralAccess({ people }: { people: ChatPeople }) {
  const org = people.visibility === 'org'
  const domain = people.domain || 'your organization'
  return (
    <div className="flex items-center gap-3 px-3 py-2">
      <span className="inline-flex size-8 flex-none items-center justify-center rounded-full bg-surface-hover text-text-muted">
        {org ? <Globe size={15} /> : <Lock size={15} />}
      </span>
      <div className="min-w-0 flex-1">
        <Select value={people.visibility} onValueChange={(v) => people.setOrg(v === 'org')}>
          <SelectTrigger
            aria-label="General access"
            size="sm"
            className="-ml-2 h-7 border-transparent px-2 font-medium text-text-strong shadow-none hover:bg-surface-hover dark:bg-transparent"
          >
            <SelectValue />
          </SelectTrigger>
          <SelectContent position="popper" align="start" className="bg-surface-panel">
            <SelectItem value="private">Only people added</SelectItem>
            <SelectItem value="org">Anyone at {domain}</SelectItem>
          </SelectContent>
        </Select>
        <p className="type-meta text-text-muted">
          {org ? 'They can read and fork it. A fork copies the whole transcript.' : 'Only the people above can open it.'}
        </p>
      </div>
    </div>
  )
}
