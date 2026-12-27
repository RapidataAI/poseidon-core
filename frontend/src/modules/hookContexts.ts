import { createContext, useContext } from 'react'
import type { Chat } from '@/api/types'
import type { RowAction } from '@/components/chat/chatRowActions'
import type { NavBadge } from '@/lib/navBadges'
import type { NavTabId } from '@/lib/navTabs'
import type { AccountAgents, Availability, ChatAgent } from '@/lib/providers'
import type { BulkChatAction } from './types'

export type ChatPatchFn = (chat: Chat) => Chat
export type ChatRowActionsFn = (chat: Chat, opts: { top: boolean; now: number }) => RowAction[]

export interface IsolatedNavBadges {
  tabs: Partial<Record<NavTabId, NavBadge>>
  waiting: Partial<Record<NavTabId, NavBadge>>
}

export interface IsolatedChatListHooks {
  patches: Record<string, ChatPatchFn | undefined>
  rowActions: Record<string, ChatRowActionsFn | undefined>
  bulkActions: Record<string, BulkChatAction[] | undefined>
}

export const IsolatedNavBadgesContext = createContext<IsolatedNavBadges | null>(null)
export const IsolatedChatListHooksContext = createContext<IsolatedChatListHooks | null>(null)
export const IsolatedAccountAgentsContext = createContext<AccountAgents | null>(null)

export function useIsolatedAccountAgents(): AccountAgents | null {
  return useContext(IsolatedAccountAgentsContext)
}

function stringRecordEqual(a?: Record<string, string>, b?: Record<string, string>): boolean {
  if (a === b) return true
  if (!a || !b) return false
  const ka = Object.keys(a)
  const kb = Object.keys(b)
  if (ka.length !== kb.length) return false
  return ka.every((k) => a[k] === b[k])
}

function chatOverridesEqual(a?: ChatAgent['chats'], b?: ChatAgent['chats']): boolean {
  if (a === b) return true
  if (!a || !b) return false
  const ka = Object.keys(a)
  const kb = Object.keys(b)
  if (ka.length !== kb.length) return false
  return ka.every((k) => a[k]?.model === b[k]?.model && a[k]?.effort === b[k]?.effort)
}

export function chatAgentEqual(a?: ChatAgent, b?: ChatAgent): boolean {
  if (a === b) return true
  if (!a || !b) return false
  return (
    a.model === b.model &&
    a.effort === b.effort &&
    a.harness === b.harness &&
    a.chat === b.chat &&
    chatOverridesEqual(a.chats, b.chats) &&
    stringRecordEqual(a.sessionModels, b.sessionModels) &&
    stringRecordEqual(a.sessionEfforts, b.sessionEfforts)
  )
}

export function availabilityRecordEqual(a?: Record<string, Availability>, b?: Record<string, Availability>): boolean {
  if (a === b) return true
  if (!a || !b) return false
  const ka = Object.keys(a)
  const kb = Object.keys(b)
  if (ka.length !== kb.length) return false
  return ka.every((k) => {
    const va = a[k]
    const vb = b[k]
    return va === vb || (!!va && !!vb && va.ok === vb.ok && va.detail === vb.detail && va.fix === vb.fix)
  })
}
