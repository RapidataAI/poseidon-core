import { useSession, useSharedPolicy, useUser, useUsers } from '@/api/hooks'
import type { Chat, SharedPolicyResponse, ShareRole, UserSummary } from '@/api/types'
import { isAllowed, listCapabilities, type CapabilityMeta } from '@/lib/sharedPolicy'
import type { ChatPeople } from '../chatRowActions'

export const PHONE = '(max-width: 639px)'

export type SharedPolicyState = ReturnType<typeof useSharedPolicy>

// Secrets and packs are files on the pod: switching them off reaches a running session only after a restart.
export const RUNNING_POD_KEYS = ['personal-secrets', 'personal-packs']

export const GROUPS = [
  { id: 'core', title: 'Core' },
  { id: 'mcp', title: 'Connected MCP servers' },
  { id: 'module', title: 'Modules' },
] as const

// listOffCapabilities is what an editor loses, in the order the API's catalog gives.
export function listOffCapabilities(data: SharedPolicyResponse): CapabilityMeta[] {
  return listCapabilities(data).filter((c) => !isAllowed(data, c.key) || !data.effective[c.key])
}

export function loadedFilesOutliveOff(data: SharedPolicyResponse): boolean {
  return RUNNING_POD_KEYS.some((k) => !(isAllowed(data, k) && data.effective[k]))
}

export type SessionState =
  | { kind: 'none' }
  | { kind: 'host'; host: UserSummary }
  | { kind: 'loading' }
  | { kind: 'error' }
  | { kind: 'unknown'; pending: UserSummary[] }
  | { kind: 'private'; off: CapabilityMeta[]; stale: boolean }
  | { kind: 'pending'; pending: UserSummary[]; off: CapabilityMeta[]; leaks: boolean; policy: 'ready' | 'loading' | 'error' }
  | { kind: 'shared'; off: CapabilityMeta[]; stale: boolean }

// describeSession is the one session state the dialog and the details pane draw, from the chat's people and its policy.
export function describeSession(people: ChatPeople, policy: SharedPolicyState): SessionState {
  const pending = people.shares.filter((s) => people.pendingOf(s) === 'edit')
  if (!people.vessel) {
    if (people.vesselUnknown) return { kind: 'unknown', pending }
    return people.hostOwner ? { kind: 'host', host: people.hostOwner } : { kind: 'none' }
  }
  const data = policy.data
  // A pending first editor keeps its Undo even while the limits it would switch off are loading or failed.
  if (!people.vessel.shared && pending.length > 0) {
    if (!data) return { kind: 'pending', pending, off: [], leaks: false, policy: policy.isLoading ? 'loading' : 'error' }
    return { kind: 'pending', pending, off: listOffCapabilities(data), leaks: loadedFilesOutliveOff(data), policy: 'ready' }
  }
  if (policy.isLoading && !data) return { kind: 'loading' }
  if (!data) return { kind: 'error' }
  const off = listOffCapabilities(data)
  const stale = policy.isRefetchError
  return people.vessel.shared ? { kind: 'shared', off, stale } : { kind: 'private', off, stale }
}

export function joinNames(names: string[], max = 3): string {
  const shown = names.slice(0, max)
  const more = names.length - shown.length
  if (more > 0) return `${shown.join(', ')} +${more}`
  if (shown.length < 2) return shown.join('')
  return `${shown.slice(0, -1).join(', ')} and ${shown.at(-1)}`
}

export const count = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`

export function describeRole(role: ShareRole, prompts: boolean): string {
  if (role === 'viewer') return 'Read the chat and fork it'
  return prompts ? 'Prompt the agent and use its terminal' : "Use the session's terminal and SSH"
}

export function useOwnerName(chat: Pick<Chat, 'ownerEmail'>): string {
  const { data: users = [] } = useUsers()
  const owner = users.find((u) => u.email === chat.ownerEmail)
  return owner?.name || chat.ownerEmail || 'Someone'
}

// useSessionControl says who decides what editors can use in a recipient's chat session; null without a session.
export function useSessionControl(chat: Pick<Chat, 'vessel' | 'hostVessel'>): string | null {
  const name = chat.vessel || chat.hostVessel
  const { data: session } = useSession(name)
  const { data: me } = useUser()
  if (!name) return null
  if (session?.ownerEmail && session.ownerEmail === me?.email) return 'You decide what editors can use'
  const owner = session?.ownerName || session?.ownerEmail
  return owner ? `${owner.split(' ')[0]} decides what editors can use` : "The session's owner decides what editors can use"
}
