import { wordingContributions } from '@/modules/slots'

// Core's plain wording of the lines a module may reword (`defineModule({ wording })`); the first
// enabled contributor that sets a line wins. Ids are a module's contract: rename one and its override is lost.
export const PLAIN = {
  'phase.running': 'Running',
  'phase.sleeping': 'Sleeping',
  'phase.failed': 'Failed',
  // chatstate.Derive's reason for a failed vessel (gateway/internal/chatstate).
  'reason.failed': 'Vessel failed',
  'gone.label': 'Expired',
  'gone.detail': 'Its pod and workspace were removed after a period of inactivity',
  'gone.notice': 'This vessel expired after a period of inactivity and its workspace was removed — it can no longer receive messages.',
  'gone.placeholder': 'This vessel expired',
  'row.failed': 'Vessel failed',
  'row.sleeping': 'Sleeping, wakes on your next message',
  'row.running': 'Running, idle',
  'row.gone': 'Expired: its vessel was removed, read-only',
  'terminal.failed': 'This vessel failed',
  'terminal.sleeping': 'This vessel is asleep',
  'terminal.wakeHint': 'Waking it starts the pod and its idle timer. The terminal opens once it’s up.',
  'terminal.wake': 'Wake it and open the terminal',
  'sleep.section': 'Sleep',
  'sleep.in': 'Sleeps in',
  'sleep.after': (idle: string) => `Sleeps after ${idle} idle`,
  'pin.forever': 'Running — pinned with no deadline',
  'pin.for': (left: string) => `Running for ${left}`,
  'pin.extend': (hours: string) => `Keep this vessel running for ${hours}`,
  'pin.keep': 'Keep running',
  'pin.wake': 'Wake',
  'pin.wakeTitle': 'Wake it and keep it running for an hour',
  'oom.title': 'Out of memory.',
  'nav.inbox': 'Inbox',
  'nav.inboxShort': 'Inbox',
  'restore.action': 'Restore chat',
  'restore.here': 'Restore it here',
  'restore.verb': 'Restore it',
  'restore.doing': 'Restoring',
}

type Plain = typeof PLAIN
export type WordId = keyof Plain
export type Wording = { [K in WordId]?: Plain[K] }

type Args<K extends WordId> = Plain[K] extends (...a: infer A) => string ? A : []

// word is line id as this deployment words it.
export function word<K extends WordId>(id: K, ...args: Args<K>): string {
  let line: unknown = PLAIN[id]
  for (const w of wordingContributions()) {
    if (w[id] !== undefined) {
      line = w[id]
      break
    }
  }
  return typeof line === 'function' ? (line as (...a: unknown[]) => string)(...args) : (line as string)
}

// stateReasonLabel is a chat's state reason as this deployment words it.
export function stateReasonLabel(reason: string): string {
  return reason === PLAIN['reason.failed'] ? word('reason.failed') : reason
}
