import type { ChatLiveState, PendingQuestion, Phase, Session, WorkState } from '@/api/types'
import { harnessLabel, sessionHarness } from '@/lib/providers'
import type { Harness } from '@/lib/providers'
import { harnessEntry } from '@/lib/agentCatalog'
import { safeCall, sessionOverlays } from '@/modules/slots'
import { word } from '@/lib/wording'

// Agent display metadata — short label + the themed CSS var used for its accent
// dot (resolves under light/dark), derived from the session's harness.
interface AgentInfo {
  short: string
  tintVar: string
}

export function agentInfo(session?: { harness?: Harness }): AgentInfo {
  const harness = sessionHarness(session)
  return { short: harnessLabel(harness), tintVar: harnessEntry(harness)?.tint ?? 'var(--text-faint)' }
}

// A busy turn that never got its Stop hook shouldn't pulse forever — a
// client-side stale backstop mirroring the server's own sweep. Measured against
// the liveness heartbeat (lastActive), which a live turn keeps fresh, so this
// only fires once a turn has genuinely gone quiet.
const WORKING_STALE_MS = 30 * 60 * 1000

// chatLive is one chat's live turn state on its vessel; an absent entry is an idle chat with no overrides.
export function chatLive(s: Session, chatId: string): ChatLiveState {
  return s.chats?.[chatId] ?? {}
}

// liveState is one chat's state, or with no chat id the whole vessel's: busiest chat wins.
function liveState(s: Session, chatId?: string): ChatLiveState {
  if (chatId !== undefined) return chatLive(s, chatId)
  const all = Object.values(s.chats ?? {})
  return all.find((a) => a.activity === 'busy') ?? all.find(inFlight) ?? all.find((a) => a.activity === 'waiting') ?? {}
}

// isOwnChat: the chat owns its vessel rather than sharing the pod. Without its live session a
// chat row only knows its pane: the owning chat's is empty.
export function isOwnChat(chat: { id: string; sessionKey?: string }, session?: { chat?: string }): boolean {
  return session?.chat ? chat.id === session.chat : !chat.sessionKey
}

// inFlight: subagents or background work (a Workflow run) the turn handed off to.
export function inFlight(a: ChatLiveState): boolean {
  return (a.subagents ?? 0) > 0 || (a.backgroundTasks ?? 0) > 0
}

// anyWorking: some chat on the vessel is busy or has work in flight, so its feeds poll fast.
export function anyWorking(s: Session): boolean {
  if (s.phase !== 'Running') return false
  return Object.values(s.chats ?? {}).some((a) => a.activity === 'busy' || inFlight(a))
}

// The functions below read one chat by its id; an omitted id means the whole vessel (any chat).

// isWorking: the agent is mid-turn (busy or work in flight) and its heartbeat is not stale.
export function isWorking(s: Session, chatId?: string): boolean {
  const a = liveState(s, chatId)
  if (s.phase !== 'Running' || (a.activity !== 'busy' && !inFlight(a))) return false
  const since = a.lastActive ?? a.activitySince
  return !since || Date.now() - new Date(since).getTime() <= WORKING_STALE_MS
}

// isWaiting: the agent is blocked on the user (a question or a plan review). No stale
// backstop: the gateway clears it the moment the pod leaves Running.
export function isWaiting(s: Session, chatId?: string): boolean {
  if (s.phase !== 'Running') return false
  if (chatId !== undefined) return chatLive(s, chatId).activity === 'waiting'
  return Object.values(s.chats ?? {}).some((a) => a.activity === 'waiting')
}

// workingSince is when the current turn began, for the "working 2m" duration.
export function workingSince(s: Session, chatId?: string): string | undefined {
  return liveState(s, chatId).activitySince
}

// waitingEntry is the state of the chat blocked on the user, if any.
function waitingEntry(s: Session, chatId?: string): ChatLiveState | undefined {
  if (!isWaiting(s, chatId)) return undefined
  return chatId !== undefined ? chatLive(s, chatId) : Object.values(s.chats ?? {}).find((a) => a.activity === 'waiting')
}

// waitingReason is the question the agent is blocked on; empty when the hook found no text.
export function waitingReason(s: Session, chatId?: string): string | undefined {
  return waitingEntry(s, chatId)?.waitingReason?.trim() || undefined
}

// waitingKind is 'plan' for an ExitPlanMode review (the chat offers Approve), else undefined.
export function waitingKind(s: Session, chatId?: string): string | undefined {
  return waitingEntry(s, chatId)?.waitingKind?.trim() || undefined
}

// undeliveredPrompt is the prompt the chat's delivery gave up on. It outlives the pod sleeping.
export function undeliveredPrompt(s: Session, chatId: string): string | undefined {
  return chatLive(s, chatId).undelivered?.trim() || undefined
}

// pendingQuestion is the AskUserQuestion the chat (or any chat) asked. It outlives the turn and
// the pod sleeping, so it does not depend on the live activity.
export function pendingQuestion(s: Session, chatId?: string): PendingQuestion | undefined {
  return s.pendingQuestions?.find((q) => chatId === undefined || q.chatId === chatId)
}

// usageLimited reports a last turn that ended on its account's usage limit; its next turn clears it.
export function usageLimited(s: Session, chatId?: string): boolean {
  if (chatId !== undefined) return !!chatLive(s, chatId).limit
  return Object.values(s.chats ?? {}).some((a) => !!a.limit)
}

// limitResumeAt is when Poseidon continues a usage-limited chat, or the vessel's earliest such chat.
export function limitResumeAt(s: Session, chatId?: string): string | undefined {
  if (s.workState === 'done') return undefined
  const states = chatId !== undefined ? [chatLive(s, chatId)] : Object.values(s.chats ?? {})
  return states
    .filter((a) => a.limit && a.limitResumeAt)
    .map((a) => a.limitResumeAt as string)
    .sort()[0]
}

// needsYou collapses every "a human must act" signal into one derived flag: the agent is blocked on
// you, a question is held, a module overlay asks, or the vessel failed or hit a dead end.
export function needsYou(s: Session, chatId?: string): boolean {
  if (isWaiting(s, chatId) || pendingQuestion(s, chatId)) return true
  // A summary row carries the gateway's verdict on its held questions and module overlays.
  if (s.needsYou) return true
  for (const [field, overlay, moduleId] of sessionOverlays()) {
    const value = s[field]
    if (overlay.needsYou && value != null && safeCall(moduleId ?? String(field), 'sessionOverlays.needsYou', () => overlay.needsYou!(value, s), false)) {
      return true
    }
  }
  return (s.phase === 'Failed' || isDeadEnd(s)) && blockSignature(s) !== s.blockDismissed
}

// blockSignature mirrors the gateway's attention.BlockState signature, which a cleared Inbox item records.
export function blockSignature(s: Session): string {
  if (s.phase === 'Failed') return 'failed'
  const keys = sessionPRs(s).map((pr) => `${pr.repo}#${pr.number}`)
  return 'closed:' + keys.sort().join(',')
}

// isDeadEnd mirrors the gateway's inbox block rule (inbox.BlockState): a session
// is a dead end only when it has PRs and *every* one is closed-unmerged. A single
// closed PR alongside an open or merged one is forward progress, not a block —
// so one closed PR no longer pins a multi-PR session to "needs you".
export function isDeadEnd(s: Session): boolean {
  const prs = sessionPRs(s)
  return prs.length > 0 && prs.every((pr) => pr.state === 'closed')
}

export function sessionPRs(s: Session): NonNullable<Session['prs']> {
  return s.prs ?? []
}

// The work-state that belongs to one chat: its durable record, else the
// live vessel — but only for the chat that owns the vessel, never a sibling.
export function chatWorkState(chat: { id: string; workState?: WorkState }, session?: { chat?: string; workState?: WorkState }): WorkState | undefined {
  if (chat.workState) return chat.workState
  return isOwnChat(chat, session) ? session?.workState : undefined
}

// Display metadata for the work-state lifecycle — label + themed accent var, one
// entry per Board column (the set is now 1:1 with the columns). Used by the
// detail panel's stage badge and the subchat chips.
export const WORK_STATE_META: Record<WorkState, { label: string; colorVar: string }> = {
  todo: { label: 'ToDo', colorVar: 'var(--status-planning)' },
  building: { label: 'Building', colorVar: 'var(--accent-cyan)' },
  review: { label: 'Review', colorVar: 'var(--status-review)' },
  done: { label: 'Done', colorVar: 'var(--status-done)' },
}

// The vessel phase as the dashboard names it; the API keeps Running / Sleeping / Failed.
export const PHASE_LABEL: Record<Phase, string> = {
  get Running() {
    return word('phase.running')
  },
  get Sleeping() {
    return word('phase.sleeping')
  },
  get Failed() {
    return word('phase.failed')
  },
}
