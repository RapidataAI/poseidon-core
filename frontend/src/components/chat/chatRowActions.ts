import { useCallback, type ComponentType } from 'react'
import { useChatShares, useReassign, useSetChatVisibility, useShareChat, useUnshareChat, useUser, useUsers } from '@/api/hooks'
import type { Chat, ShareRecipient, ShareRole, UserSummary as User } from '@/api/types'
import { timeAgo } from '@/lib/format'
import { flash } from '@/lib/keymap'
import { actLater, undoAction, usePendingIds, useUndoableIds } from '@/lib/pendingAction'

export type CoreRowActionId = 'read' | 'done' | 'pin' | 'group' | 'ungroup' | 'snooze' | 'side' | 'dump' | 'share' | 'rename' | 'fork' | 'transfer' | 'delete'
export type RowActionId = CoreRowActionId | (string & {})

// One thing a chat row can do. Transfer picks a person, so each surface draws its own picker.
// An action with choices (snooze) runs one of them instead of run.
export interface RowAction {
  id: RowActionId
  label: string
  run: () => void
  danger?: boolean
  choices?: { id: string; label: string; hint?: string; run: () => void }[]
  // Show as a hover button when true (requires Icon and no choices); false keeps it in the menu.
  frequent?: boolean
  // Drawn on the row's hover button when the action is frequent.
  Icon?: ComponentType<{ size?: number }>
}

// The row shows these as buttons on hover, so a device with hover leaves them out of its menu.
export const FREQUENT: RowActionId[] = ['read', 'done', 'pin']

export function isFrequentRowAction(action: Pick<RowAction, 'id' | 'frequent' | 'Icon' | 'choices'>): boolean {
  if (action.frequent === true) return Boolean(action.Icon && !action.choices?.length)
  if (action.frequent === false) return false
  return FREQUENT.includes(action.id)
}

// Pending share actions inside their undo window, keyed `${chatId}:${userId}`.
export const SHARE_REMOVE = 'chat.share.remove'
export const SHARE_EDIT = 'chat.share.edit'

export type PendingShare = 'remove' | 'edit'

export const shareKey = (chatId: string, userId: string) => `${chatId}:${userId}`
export const displayName = (u: Pick<User, 'name' | 'email'>) => u.name || u.email

// The people a first-editor invite stages: they show as pending editors before any share reaches the server.
const staged = new Map<string, User>()

export const ROLE_LABEL: Record<ShareRole, string> = { viewer: 'Can view', collaborator: 'Can edit' }

// promptsHere is whether an editor can prompt in the chat: the dashboard addresses a dashboard chat's agent, and a
// channel chat's only once it is detached onto its host vessel; otherwise an editor gets the terminal and SSH alone.
export function promptsHere(chat: Pick<Chat, 'source' | 'detached'>): boolean {
  return chat.source === 'dashboard' || !!chat.detached
}

// useShareSummary is a chat's shares as every surface draws them, an inheriting chat's taken from (and `chatId`
// naming) its ancestor: `people` leaves out pending removals, `pending` is each action still in its undo window.
export function useShareSummary(chat?: Pick<Chat, 'id' | 'visibility'>) {
  const own = useChatShares(chat?.id)
  const inheritsFrom = own.data?.inheritsFrom
  const ancestor = useChatShares(inheritsFrom?.id)
  const query = inheritsFrom ? ancestor : own
  const chatId = inheritsFrom?.id ?? chat?.id
  const removing = usePendingIds(SHARE_REMOVE)
  const upgrading = usePendingIds(SHARE_EDIT)
  const saved = query.data?.items ?? []
  const items = [...saved]
  const pending = new Map<string, PendingShare>()
  if (chatId) {
    for (const key of upgrading) {
      const u = staged.get(key)
      if (u && key.startsWith(`${chatId}:`) && !saved.some((p) => p.id === u.id)) items.push({ ...u, role: 'collaborator', via: 'share' })
    }
    for (const p of items) {
      const key = shareKey(chatId, p.id)
      if (removing.has(key)) pending.set(p.id, 'remove')
      else if (upgrading.has(key)) pending.set(p.id, 'edit')
    }
  }
  // A body without `vessel` comes from a gateway older than the visibility and vessel fields.
  const legacy = !!query.data && !('vessel' in query.data)
  const visibility = query.data?.visibility ?? (inheritsFrom ? undefined : chat?.visibility) ?? 'private'
  return {
    chatId,
    inheritsFrom,
    data: query.data,
    legacy,
    isLoading: own.isLoading || query.isLoading,
    error: own.error ?? query.error,
    saved,
    items,
    people: items.filter((p) => pending.get(p.id) !== 'remove'),
    pending,
    visibility,
    org: visibility === 'org',
  }
}

// useChatPeople is a chat's people as its author manages them, on the ancestor it inherits from if any: shares,
// the host vessel's state (owner only), and the writes, each cancelling that person's pending one first.
export function useChatPeople(chat: Pick<Chat, 'id' | 'visibility'>) {
  const { data: users = [] } = useUsers()
  const { data: me } = useUser()
  const summary = useShareSummary(chat)
  const { data, legacy, isLoading, error, saved, items: shares, pending, visibility, inheritsFrom } = summary
  const chatId = summary.chatId ?? chat.id
  const share = useShareChat()
  const unshare = useUnshareChat()
  const setVisibility = useSetChatVisibility()
  const undoableRemoves = useUndoableIds(SHARE_REMOVE)
  const undoableEdits = useUndoableIds(SHARE_EDIT)
  const vessel = data?.vessel ?? null
  const vesselUnknown = legacy || !!data?.vesselUnknown

  // cancel drops u's pending actions still in their undo window; true when it dropped one.
  const cancel = (u: User): boolean => {
    let dropped = false
    while (undoAction({ id: shareKey(chatId, u.id) })) dropped = true
    return dropped
  }
  // With the vessel's state unknown, the first editor may be the one that turns on shared mode.
  const mayShareVessel = vessel ? !vessel.shared : vesselUnknown && !saved.some((x) => x.role === 'collaborator' && x.via === 'share')

  // setRole sends role unless it is the saved one; a first editor waits out its undo window.
  function setRole(u: User, role: ShareRole, failed = `Couldn't change ${displayName(u)}'s access`) {
    cancel(u)
    if (saved.find((x) => x.id === u.id)?.role === role) return
    const send = () => share.mutateAsync({ chatId, userId: u.id, role, user: u }).catch(() => flash(failed))
    if (role !== 'collaborator' || !mayShareVessel) {
      void send()
      return
    }
    const key = shareKey(chatId, u.id)
    staged.set(key, u)
    actLater(
      SHARE_EDIT,
      [key],
      `${displayName(u)} can edit`,
      () => send().finally(() => staged.delete(key)),
      () => staged.delete(key),
    )
  }

  return {
    chatId,
    users,
    me,
    isLoading,
    error,
    shares,
    visibility,
    vessel,
    vesselPeople: data?.vesselPeople ?? [],
    vesselUnknown,
    hostOwner: data?.hostOwner,
    inheritsFrom,
    domain: (me?.email ?? '').split('@')[1] ?? '',
    pendingOf: (u: User): PendingShare | undefined => pending.get(u.id),
    canUndo: (u: User) => undoableRemoves.has(shareKey(chatId, u.id)) || undoableEdits.has(shareKey(chatId, u.id)),
    cancel,
    // add posts no role for a viewer, so an existing editor keeps theirs; a first editor is staged and sent as
    // one editor share once its undo window closes.
    add: (u: User, role: ShareRole = 'viewer') => {
      // Re-adding someone whose removal hasn't been sent yet keeps them; a POST could re-share descendants.
      // A removal already on its way is not cancelled, so the POST queues behind it.
      if (pending.get(u.id) === 'remove' && cancel(u)) {
        setRole(u, role)
        return
      }
      cancel(u)
      if (role === 'collaborator' && mayShareVessel) {
        setRole(u, role, `Couldn't share with ${displayName(u)}`)
        return
      }
      share.mutateAsync({ chatId, userId: u.id, role: role === 'collaborator' ? role : undefined, user: u }).then(
        (next) => {
          const granted = next.items.find((x) => x.id === u.id)?.role ?? role
          flash(`Shared with ${displayName(u)} · ${ROLE_LABEL[granted].toLowerCase()}`)
        },
        () => flash(`Couldn't share with ${displayName(u)}`),
      )
    },
    setRole,
    remove: (u: User) => {
      // A staged first editor has no share to delete.
      if (cancel(u) && !saved.some((x) => x.id === u.id)) return
      actLater(SHARE_REMOVE, [shareKey(chatId, u.id)], `Removed ${displayName(u)}`, () =>
        unshare.mutateAsync({ chatId, userId: u.id }).catch(() => flash(`Couldn't remove ${displayName(u)}`)),
      )
    },
    setOrg: (on: boolean) => {
      setVisibility
        .mutateAsync({ chatId, visibility: on ? 'org' : 'private' })
        .catch(() => flash("Couldn't change who in your organization can open it"))
    },
  }
}

export type ChatPeople = ReturnType<typeof useChatPeople>

// useTransferChat hands the chat's own vessel, and so the chat, to another person.
export function useTransferChat(chat?: Chat) {
  const { data: users = [] } = useUsers()
  const { mutate } = useReassign()
  const vessel = chat?.vessel
  const transfer = useCallback(
    (userId: string) => {
      if (vessel) mutate({ name: vessel, userId })
    },
    [vessel, mutate],
  )
  return { users, transfer }
}

// sharedNote says who put a person on a chat, and when; empty for a share from before it was recorded.
export function sharedNote(r: ShareRecipient | undefined, me?: string): string {
  if (!r?.sharedBy) return ''
  const when = r.sharedAt ? ` · ${timeAgo(r.sharedAt)}` : ''
  const who = r.sharedBy.email === me ? 'you' : r.sharedBy.name || r.sharedBy.email
  return `shared by ${who}${when}`
}

// focusRename puts the caret in the open rename field, once a closing menu or dialog lets go of focus.
export function focusRename() {
  document.querySelector<HTMLInputElement>('input[data-rename]')?.focus()
}
