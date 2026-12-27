import { useCallback, useMemo, useState, type ComponentType, type ReactNode } from 'react'
import { X, GitPullRequest, ExternalLink, CheckCircle2, MessagesSquare, Minimize2, RotateCw, UserCog, ListPlus, Coffee, Moon, Cpu, HardDrive } from 'lucide-react'
import { useNavigate } from 'react-router-dom'
import type { Chat, Session, SessionPacks, ShareRole } from '@/api/types'
import { useChatShares, useResizeDisk, useRestart, useSleepSettings, useUser, useAddChatToList, useRemoveChatFromList } from '@/api/hooks'
import { agentInfo, chatWorkState, isOwnChat } from '@/lib/sessions'
import { chatModel, effectiveModel, sessionHarness, type ChatAgent } from '@/lib/providers'
import { formatTokens, isFuture, timeAgo, timeUntil } from '@/lib/format'
import { Avatar } from '@/components/Avatar'
import { ReassignPicker } from '@/components/shared/ReassignPicker'
import { openShareDialog } from '@/lib/shareDialog'
import { SessionLine, ShareAvatars } from './share/ShareDialog'
import { describeRole } from './share/session'
import { promptsHere, ROLE_LABEL, useShareSummary } from './chatRowActions'
import { useCompactAction, useCompleteChat, useContextTurns, useHostActions } from './chatActions'
import { RestartPrompt } from './RestartPrompt'
import { useRestartGuard } from './restartGuard'
import { chatAgentEqual } from '@/modules/hookContexts'
import { ChatSlotHooksBridge } from '@/modules/HookIsolation'
import { chatSlot, contributors, hostFactSlot, safeCall } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { Logins } from './Logins'
import { useLayoutParts, type ChatDetailsProps } from '@/lib/layoutParts'
import { contextTokens, goneLabel, type ChatHostGone } from '@/lib/chat'
import { cn } from '@/lib/utils'
import { word } from '@/lib/wording'

const ACTION_BTN =
  'flex w-full items-center justify-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-3 py-2 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong disabled:opacity-60'

// SharedWithYou names who shared the chat with you, and when; nothing for an org link.
export function SharedWithYou({ chat }: { chat: Chat }) {
  const { data: me } = useUser()
  const { data } = useChatShares(chat.id)
  const mine = data?.items?.find((r) => r.email === me?.email)
  if (!mine?.sharedBy) return null
  return (
    <div className="flex items-center gap-2 type-meta text-text-muted">
      <Avatar name={mine.sharedBy.name} email={mine.sharedBy.email} sizePx={16} />
      <span className="min-w-0 truncate">
        Shared with you by {mine.sharedBy.name || mine.sharedBy.email}
        {mine.sharedAt && ` · ${timeAgo(mine.sharedAt)}`}
      </span>
    </div>
  )
}

// AccessSummary is the drawer's Access row: who the author shares with, or what a recipient may do.
export function AccessSummary({ chat }: { chat: Chat }) {
  return (
    <section>
      <SectionHead title="Access" />
      {chat.ownerEmail ? <RecipientAccess chat={chat} /> : <AuthorAccess chat={chat} />}
      <SessionLine chat={chat} />
    </section>
  )
}

function AuthorAccess({ chat }: { chat: Chat }) {
  const { data, people, org, isLoading, error } = useShareSummary(chat)
  const { data: me } = useUser()
  const n = people.length
  const domain = (me?.email ?? '').split('@')[1] || 'your organization'
  const host = data?.hostOwner && (data.hostOwner.name || data.hostOwner.email)
  const who = [host, n > 0 && `${n} ${n === 1 ? 'person' : 'people'}`, org && `anyone at ${domain}`].filter(Boolean).join(' and ')
  const summary = isLoading ? 'Loading…' : error ? "Couldn't load who has access" : who ? `Shared with ${who}` : 'Only you'
  return (
    <div className="flex items-center gap-2.5">
      <ShareAvatars people={people} org={org} />
      <div className="min-w-0 flex-1 truncate type-ui text-text-strong">{summary}</div>
      <button
        type="button"
        onClick={() => openShareDialog(chat.id)}
        className="flex-none rounded-md border border-border-hairline px-2 py-1 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong"
      >
        Manage
      </button>
    </div>
  )
}

function RecipientAccess({ chat }: { chat: Chat }) {
  const role: ShareRole = chat.viewOnly ? 'viewer' : 'collaborator'
  return (
    <div className="space-y-1.5">
      <div className="flex items-center gap-2">
        <span className="flex-none rounded-full border border-border-hairline px-2 py-0.5 type-meta text-text-muted">
          {ROLE_LABEL[role]}
        </span>
        <span className="min-w-0 flex-1 truncate type-meta text-text-faint">{describeRole(role, promptsHere(chat))}</span>
      </div>
      <SharedWithYou chat={chat} />
    </div>
  )
}

export function ContextDrawer({ chat, session, gone, onClose }: ChatDetailsProps & { onClose: () => void }) {
  const drawer = useLayoutParts().drawer
  const Body = drawer?.Body ?? ContextBody
  return (
    <aside data-part="drawer" className="flex w-[300px] flex-none flex-col border-l border-border-hairline bg-surface-panel">
      <div className={cn('flex flex-none items-center justify-between border-b border-border-hairline px-4', drawer?.fullHeight ? 'h-12 pr-2' : 'h-14')}>
        <span className="type-heading text-text-strong">{drawer?.title ?? 'Context'}</span>
        <button onClick={onClose} aria-label="Close" className="rounded-md p-1.5 text-text-muted hover:bg-surface-hover hover:text-text-strong">
          <X size={16} />
        </button>
      </div>
      <div className={cn('scroll min-h-0 flex-1 overflow-y-auto type-ui', !drawer?.Body && 'space-y-5 p-4')}>
        <Body chat={chat} session={session} gone={gone} />
      </div>
    </aside>
  )
}

export function ContextBody({ chat, session, gone }: ChatDetailsProps) {
  const agent = agentInfo(session)
  return (
    <>
      <AccessSummary chat={chat} />
      <ChatFacts chat={chat} session={session} gone={gone} />
      <ContextUsage chat={chat} session={session} tintVar={agent.tintVar} gone={gone} />
      <PullRequestList chat={chat} session={session} />
      {chatSlot('ChatDrawerSection').map(({ id, Component }) => (
        <SlotBoundary key={id} moduleId={id} slot="ChatDrawerSection" resetKey={chat.id}>
          <Component chat={chat} session={session} sessionKey={chat.sessionKey ?? ''} gone={gone} />
        </SlotBoundary>
      ))}
      <CompleteButton chat={chat} session={session} />
      {chat.ownerEmail && <AddToListSection chat={chat} />}
      {!gone && <Ownership chat={chat} session={session} />}
      {gone ? (
        chat.vessel && (
          <Section title="Host">
            <Row label="Vessel" value={chat.vessel} mono />
            <Row label="Phase" value={goneLabel(gone)} />
          </Section>
        )
      ) : (
        <>
          <HostSection chat={chat} session={session} />
          <Sleep chat={chat} session={session} />
        </>
      )}
    </>
  )
}

export function ChatFacts({ chat, session, gone }: { chat: Chat; session?: Session; gone?: ChatHostGone }) {
  const slotProps = useMemo(
    () => ({ chat, session, sessionKey: chat.sessionKey ?? '', gone }),
    [chat, session, gone],
  )
  const [goneAgents, setGoneAgents] = useState<Record<string, ChatAgent | undefined>>({})
  const onGoneAgent = useCallback((id: string, next: ChatAgent | undefined) => {
    setGoneAgents((prev) => (chatAgentEqual(prev[id], next) ? prev : { ...prev, [id]: next }))
  }, [])
  const ran = gone
    ? contributors()
        .map((c) => goneAgents[c.id])
        .find((v) => v !== undefined)
    : session
  const agent = agentInfo(ran)
  const workState = chatWorkState(chat, session)
  return (
    <Section title="Chat">
      <ChatSlotHooksBridge props={slotProps} onAgent={onGoneAgent} />
      <Row label="Title" value={chat.title || (isOwnChat(chat, session) ? session?.summary : undefined) || chat.preview || '—'} />
      <Row label="Source" value={chat.source} />
      <Row
        label="Agent"
        value={
          <span className="inline-flex items-center gap-1.5">
            <span className="size-2 rounded-full" style={{ background: agent.tintVar }} />
            {agent.short}
            {(() => {
              if (!ran) return ''
              const m = effectiveModel(chatModel(chat, ran), sessionHarness(ran))
              if (!m.id) return ''
              return ` · ${m.id}${m.isDefault ? ' (default)' : ''}`
            })()}
          </span>
        }
      />
      {session?.mode && <Row label="Mode" value={session.mode} />}
      {workState && <Row label="State" value={workState} />}
      {chat.createdAt && <Row label="Started" value={timeAgo(chat.createdAt)} />}
      {chat.lastActive && <Row label="Active" value={timeAgo(chat.lastActive)} />}
    </Section>
  )
}

export function PullRequestList({ chat, session }: { chat: Chat; session?: Session }) {
  const vesselPRs = session?.prs ?? []
  const prs = chat.prs?.length ? chat.prs : isOwnChat(chat, session) ? vesselPRs : []
  if (prs.length === 0) return null
  return (
    <Section title="Pull requests">
      <div className="space-y-1.5">
        {prs.map((pr) => (
          <a
            key={`${pr.repo}-${pr.number}`}
            href={pr.url}
            target="_blank"
            rel="noreferrer"
            className="flex items-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-3 py-2 hover:border-border-strong"
          >
            <GitPullRequest size={14} className="text-status-merged" />
            <span className="min-w-0 flex-1 truncate text-text-body">
              {pr.repo.split('/').pop()} #{pr.number}
            </span>
            {pr.state && pr.state !== 'open' && <span className="type-meta text-text-faint">{pr.state}</span>}
            <ExternalLink size={12} className="text-text-faint" />
          </a>
        ))}
      </div>
    </Section>
  )
}

export function CompleteButton({ chat }: { chat: Chat; session?: Session }) {
  const complete = useCompleteChat(chat)
  if (complete.canComplete) {
    return (
      <button
        onClick={complete.run}
        className="flex w-full items-center justify-center gap-2 rounded-lg border border-status-done/40 bg-status-done/10 px-3 py-2 type-ui font-medium text-status-done hover:border-status-done/70 disabled:opacity-60"
      >
        <CheckCircle2 size={14} /> {complete.label}
      </button>
    )
  }
  if (!complete.done) return null
  return (
    <div className="flex w-full items-center justify-center gap-2 rounded-lg border border-status-done/40 bg-status-done/10 px-3 py-2 type-ui font-medium text-status-done">
      <CheckCircle2 size={14} /> Completed
    </div>
  )
}

// Owner-only and 1:1 vessel chats only (shared-vessel sibling chats cannot transfer ownership).
export function Ownership({ chat, session }: { chat: Chat; session?: Session }) {
  if (chat.viewOnly || chat.ownerEmail || !chat.vessel || !isOwnChat(chat, session)) return null
  return <TransferOwnerSection chat={chat} />
}

export function HostSection({ chat, session }: { chat: Chat; session?: Session }) {
  const host = useHostActions(chat, session)
  if (!host.vessel) return null
  return (
    <Section title="Host">
      <Row label="Vessel" value={host.vessel} mono />
      {!isOwnChat(chat, session) && <Row label="Type" value="Shared vessel" />}
      <Row label="Owner" value={session?.ownerName || session?.ownerEmail || '—'} />
      <HostFacts chat={chat} session={session} vessel={host.vessel} Line={Row} />
      <Logins chat={chat} session={session} vessel={host.vessel} />
      {session?.packs && <PacksRow vessel={host.vessel} packs={session.packs} readOnly={chat.viewOnly} session={session} chat={chat} />}
      {session?.phase && <Row label="Phase" value={session.phase} />}
      {session && <Row label="Machine" value={host.machineLabel} />}
      {!chat.viewOnly && <HostButtons host={host} />}
    </Section>
  )
}

function HostButtons({ host }: { host: ReturnType<typeof useHostActions> }) {
  const warnBtn =
    'flex w-full items-center justify-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-3 py-2 type-ui font-medium text-text-muted hover:border-status-review/70 hover:text-status-review disabled:opacity-60'
  return (
    <>
      <button onClick={host.newChat.run} disabled={host.newChat.pending} className={cn('mt-1', ACTION_BTN)}>
        <MessagesSquare size={14} /> New chat on this vessel
      </button>
      {host.restart.available && (
        <button onClick={host.restart.run} disabled={host.restart.pending} className={warnBtn}>
          <RotateCw size={14} className={host.restart.pending ? 'animate-spin' : undefined} /> Restart pod
        </button>
      )}
      {host.restartAs.targets.map((m) => (
        <button key={m.name} onClick={() => host.restartAs.run(m.name)} disabled={host.restartAs.pending} className={warnBtn}>
          <Cpu size={14} /> Restart as {m.label}
        </button>
      ))}
      <RestartPrompt guard={host.guard} />
    </>
  )
}

export function Sleep({ chat, session }: { chat: Chat; session?: Session }) {
  const hostVessel = session?.name || chat.vessel
  return hostVessel && !chat.viewOnly ? <SleepSection vessel={hostVessel} session={session} /> : null
}

export function AddToListSection({ chat }: { chat: Chat }) {
  const navigate = useNavigate()
  const addToList = useAddChatToList()
  const removeFromList = useRemoveChatFromList()
  if (chat.inMyList) {
    return (
      <button
        // Navigate away on removal so the sidebar query settling doesn't show "Chat not found".
        onClick={() => removeFromList.mutate({ chatId: chat.id }, { onSuccess: () => navigate('/') })}
        disabled={removeFromList.isPending}
        title="Remove this chat from your list — the owner's chat and its session are untouched"
        className="group/list flex w-full items-center justify-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-3 py-2 type-ui font-medium text-text-muted hover:border-status-failed/60 hover:text-status-failed disabled:opacity-60"
      >
        <CheckCircle2 size={14} className="text-status-done group-hover/list:hidden" />
        <X size={14} className="hidden group-hover/list:block" />
        <span className="group-hover/list:hidden">In your list</span>
        <span className="hidden group-hover/list:block">Remove from my list</span>
      </button>
    )
  }
  return (
    <button onClick={() => addToList.mutate({ chatId: chat.id })} disabled={addToList.isPending} className={ACTION_BTN}>
      <ListPlus size={14} /> Add to my list
    </button>
  )
}

export function TransferOwnerSection({ chat }: { chat: Chat }) {
  const { data: me } = useUser()
  return (
    <Section title="Owner">
      <ReassignPicker name={chat.vessel ?? null} currentEmail={me?.email} align="start">
        <button className={ACTION_BTN}>
          <UserCog size={14} /> Transfer ownership
        </button>
      </ReassignPicker>
    </Section>
  )
}

// HostFacts draws each module's line about the chat's host with the layout's own row.
export function HostFacts({
  chat,
  session,
  vessel,
  Line,
}: {
  chat: Chat
  session?: Session
  vessel: string
  Line: ComponentType<{ label: string; value: ReactNode }>
}) {
  if (!session) return null
  const props = { chat, session, vessel }
  return hostFactSlot().map(({ id, fact }) =>
    safeCall(id, 'hostFacts.shows', () => fact.shows(props), false) ? (
      <Line
        key={`${id}:${fact.id}`}
        label={fact.label}
        value={
          <SlotBoundary moduleId={id} slot="HostFact" resetKey={chat.id}>
            <fact.Value {...props} />
          </SlotBoundary>
        }
      />
    ) : null,
  )
}

export function ContextUsage({
  chat,
  session,
  tintVar,
  gone,
}: {
  chat: Chat
  session?: Session
  tintVar: string
  gone?: ChatHostGone
}) {
  const { messages, turns, hasOlder } = useContextTurns(chat.id)
  const series = turns.map(contextTokens)
  const compactVessel = session?.name || chat.vessel
  const canCompact = !chat.viewOnly && !gone && !!compactVessel && session?.phase === 'Running'
  const compact = useCompactAction(compactVessel, chat)

  if (series.length === 0 && !canCompact) return null
  const current = series[series.length - 1]
  const peak = Math.max(...series)
  const generated = messages.reduce((sum, m) => sum + (m.usage?.output ?? 0), 0)
  return (
    <Section title="Context">
      {series.length > 0 && (
        <div className="space-y-2">
          <div className="flex items-baseline justify-between">
            <span className="type-heading tabular-nums text-text-strong">{formatTokens(current)}</span>
            <span className="type-meta text-text-faint">tokens in context</span>
          </div>
          <Sparkline values={series} color={tintVar} />
          <div className="flex items-baseline justify-between type-meta text-text-faint">
            <span>{hasOlder ? `peak (recent) ${formatTokens(peak)}` : `peak ${formatTokens(peak)}`}</span>
            <span>{hasOlder ? `${formatTokens(generated)} generated (recent)` : `${formatTokens(generated)} generated`}</span>
          </div>
        </div>
      )}
      {canCompact && (
        <button
          onClick={compact.run}
          disabled={compact.pending}
          title="Summarize the conversation so far to free context. Runs the agent's own compaction, whichever harness this session is on."
          className={cn('mt-1', ACTION_BTN)}
        >
          <Minimize2 size={14} className={compact.pending ? 'animate-pulse' : undefined} />
          {compact.queued ? 'Compaction queued' : 'Compact context'}
        </button>
      )}
    </Section>
  )
}

export function Sparkline({ values, color, className }: { values: number[]; color: string; className?: string }) {
  const W = 260
  const H = 40
  const pad = 2
  const max = Math.max(...values, 1)
  const n = values.length
  const x = (i: number) => (n <= 1 ? W - pad : pad + (i * (W - 2 * pad)) / (n - 1))
  const y = (v: number) => H - pad - (v / max) * (H - 2 * pad)
  const line = values.map((v, i) => `${i === 0 ? 'M' : 'L'}${x(i).toFixed(1)},${y(v).toFixed(1)}`).join(' ')
  const area = `${line} L${x(n - 1).toFixed(1)},${H - pad} L${x(0).toFixed(1)},${H - pad} Z`
  return (
    <svg
      viewBox={`0 0 ${W} ${H}`}
      preserveAspectRatio="none"
      className={cn('h-10 w-full rounded-md bg-surface-inset', className)}
      role="img"
      aria-label="Context size per turn"
    >
      <path d={area} fill={color} fillOpacity={0.15} />
      <path d={line} fill="none" stroke={color} strokeWidth={1.5} vectorEffect="non-scaling-stroke" />
    </svg>
  )
}

const IDLE_TIMEOUT_OPTIONS = [15, 30, 60, 120, 240, 480, 1440]
const EXTEND_HOURS = [1, 4, 8, 24]
const MAX_PIN_HOURS = 240
const RETAIN_DAYS = 30
const MAX_RETAIN_DAYS = 90

function idleTimeoutLabel(mins: number): string {
  if (mins < 60) return `${mins} min`
  return `${Math.round(mins / 60)} h`
}

function SleepSection({ vessel, session }: { vessel: string; session?: Session }) {
  const keepWarm = session?.keepWarm ?? false
  const until = session?.keepWarmUntil
  const pinnedUntil = !keepWarm && isFuture(until) ? until : undefined
  const idleMinutes = session?.idleTimeoutMinutes ?? 0
  const status = keepWarm
    ? word('pin.forever')
    : pinnedUntil
      ? word('pin.for', timeUntil(pinnedUntil))
      : idleMinutes
        ? word('sleep.after', idleTimeoutLabel(idleMinutes))
        : '—'

  return (
    <Section title={word('sleep.section')}>
      <Row
        label="Status"
        value={
          <span className="inline-flex items-center gap-1.5">
            {keepWarm || pinnedUntil ? <Coffee size={12} className="text-status-review" /> : <Moon size={12} className="text-text-faint" />}
            {status}
          </span>
        }
      />
      <SleepControls vessel={vessel} session={session} />
    </Section>
  )
}

export function SleepControls({ vessel, session }: { vessel: string; session?: Session }) {
  const sleepSettings = useSleepSettings()
  const resizeDisk = useResizeDisk()
  const keepWarm = session?.keepWarm ?? false
  const pinnedUntil = !keepWarm && isFuture(session?.keepWarmUntil) ? session?.keepWarmUntil : undefined
  const idleMinutes = session?.idleTimeoutMinutes ?? 0
  const retainUntil = isFuture(session?.retainUntil) ? session?.retainUntil : undefined
  const diskGi = session?.storageSizeGi ?? 4
  const nextDiskGi = diskGi < 20 ? 20 : diskGi < 50 ? 50 : null
  const set = (body: { idleTimeoutMinutes?: number; extendHours?: number; retainDays?: number }) => {
    if (sleepSettings.isPending) return
    sleepSettings.mutate({ vessel, ...body })
  }
  return (
    <>
      <Row
        label="Idle timeout"
        value={
          <select
            value={String(idleMinutes || 60)}
            disabled={sleepSettings.isPending}
            onChange={(e) => set({ idleTimeoutMinutes: Number(e.target.value) })}
            className="rounded-md border border-border-hairline bg-surface-panel px-2 py-1 type-ui font-medium text-text-muted focus:outline-none disabled:opacity-60"
          >
            {IDLE_TIMEOUT_OPTIONS.map((m) => (
              <option key={m} value={m}>
                {idleTimeoutLabel(m)}
              </option>
            ))}
          </select>
        }
      />
      <div className="flex gap-1.5">
        {EXTEND_HOURS.map((h) => (
          <button
            key={h}
            onClick={() => set({ extendHours: h })}
            disabled={sleepSettings.isPending || keepWarm}
            title={word('pin.extend', `${h} more hour${h > 1 ? 's' : ''} — up to ${MAX_PIN_HOURS}h out`)}
            className="flex-1 rounded-lg border border-border-hairline bg-surface-card px-2 py-1.5 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong disabled:opacity-40"
          >
            +{h}h
          </button>
        ))}
      </div>
      {pinnedUntil && (
        <button
          onClick={() => set({ extendHours: 0 })}
          disabled={sleepSettings.isPending}
          className="flex w-full items-center justify-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-3 py-2 type-ui font-medium text-text-muted hover:border-status-failed/60 hover:text-status-failed disabled:opacity-60"
        >
          <X size={14} /> Cancel extension
        </button>
      )}
      <Row
        label="Disk"
        value={
          <span className="inline-flex items-center gap-1.5">
            <HardDrive size={12} className={retainUntil ? 'text-status-review' : 'text-text-faint'} />
            {diskGi} GiB · {retainUntil ? `Kept until ${new Date(retainUntil).toLocaleDateString()}` : 'Default retention'}
          </span>
        }
      />
      <div className="flex gap-1.5">
        <button
          onClick={() => set({ retainDays: RETAIN_DAYS })}
          disabled={sleepSettings.isPending}
          title={`Keep this vessel's disk ${RETAIN_DAYS} more days, however long it sleeps — up to ${MAX_RETAIN_DAYS} days out`}
          className="flex-1 rounded-lg border border-border-hairline bg-surface-card px-2 py-1.5 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong disabled:opacity-40"
        >
          Keep +{RETAIN_DAYS}d
        </button>
        {nextDiskGi && (
          <button
            onClick={() => resizeDisk.mutate({ vessel, sizeGi: nextDiskGi })}
            disabled={resizeDisk.isPending}
            title={`Grow /data PVC from ${diskGi} GiB to ${nextDiskGi} GiB (takes ~5–10 min online; works even when Failed or Sleeping)`}
            className="flex-1 rounded-lg border border-border-hairline bg-surface-card px-2 py-1.5 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong disabled:opacity-40"
          >
            {resizeDisk.isPending ? 'Growing…' : `Grow to ${nextDiskGi} GiB`}
          </button>
        )}
      </div>
      {resizeDisk.isSuccess && (
        <div className="type-meta text-text-muted">Disk expansion requested (~5–10 min to apply).</div>
      )}
      {resizeDisk.isError && <div className="type-meta text-status-failed">Could not resize disk.</div>}
      {sleepSettings.isError && <div className="type-meta text-status-failed">Could not update sleep settings.</div>}
    </>
  )
}

export function PacksRow({ vessel, packs, readOnly, session, chat }: { vessel: string; packs: SessionPacks; readOnly?: boolean; session?: Session; chat?: Chat }) {
  const restart = useRestart()
  const guard = useRestartGuard(vessel, session, chat)
  const updates = packs.updates ?? []
  const canRestart = !readOnly && session?.phase === 'Running'
  return (
    <>
      <Row
        label="Packs"
        value={
          <span title={packs.packs.join(', ')}>
            {packs.packs.map((p) => p.replace(/^(org|team|user)\//, '')).join(' · ')}
          </span>
        }
      />
      {packs.shadows?.map((s) => (
        <Row key={s.skill} label="Shadow" value={`${s.skill}: ${s.winner} over ${s.shadowed}`} />
      ))}
      {updates.length > 0 && !readOnly && (
        <div className="space-y-0.5">
          <div className="flex items-center justify-between gap-3">
            <span className="type-meta text-text-muted">
              {updates.length} update{updates.length === 1 ? '' : 's'} on restart
            </span>
            {canRestart && (
              <button
                type="button"
                onClick={() =>
                  guard.request({
                    action: 'Restart pod',
                    done: 'Restarted the pod',
                    detail: 'Each picks up these updates; a turn in flight stops, every conversation continues.',
                    run: () => restart.mutate(vessel),
                  })
                }
                disabled={restart.isPending}
                title="A restart runs the newest packs and MCP servers; the conversation continues"
                className="flex-none rounded-md border border-border-hairline px-2 py-0.5 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong disabled:opacity-60"
              >
                {restart.isPending ? 'Restarting…' : 'Restart'}
              </button>
            )}
          </div>
          <ul>
            {updates.map((u, i) => (
              <li key={i} className="truncate type-meta text-text-faint">
                {describeUpdate(u)}
              </li>
            ))}
          </ul>
        </div>
      )}
      <RestartPrompt guard={guard} />
    </>
  )
}

function describeUpdate(u: NonNullable<SessionPacks['updates']>[number]): string {
  const name = (u.pack ?? '').replace(/^(org|team|user)\//, '')
  switch (u.change) {
    case 'newer':
      return `${name} r${u.from}→r${u.to}`
    case 'added':
      return `+${name}`
    case 'removed':
      return `−${name}`
    case 'settings':
      return 'settings'
    case 'mcp-added':
      return `added MCP ${u.server}`
    case 'mcp-removed':
      return `removed MCP ${u.server}`
    case 'mcp-key':
      return `${u.server} key set`
    case 'mcp-connected':
      return `${u.server} connected`
    default:
      return u.server ?? u.change
  }
}

export function SectionHead({ title, meta }: { title: string; meta?: React.ReactNode }) {
  return (
    <div data-part="drawer-head" className="mb-2 flex items-baseline justify-between gap-2 text-text-faint">
      <h3 className="flex-none type-label">{title}</h3>
      {meta && <span className="min-w-0 truncate type-meta">{meta}</span>}
    </div>
  )
}

export function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div>
      <div className="mb-2 type-label text-text-faint">{title}</div>
      <div className="space-y-1.5">{children}</div>
    </div>
  )
}

export function Row({ label, value, mono }: { label: string; value: React.ReactNode; mono?: boolean }) {
  return (
    <div className="flex items-baseline justify-between gap-3">
      <span className="flex-none text-text-faint">{label}</span>
      <span className={`min-w-0 truncate text-right text-text-body ${mono ? 'type-code' : ''}`}>{value}</span>
    </div>
  )
}
