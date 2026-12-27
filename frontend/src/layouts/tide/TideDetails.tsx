import { useEffect, useState } from 'react'
import { Cpu, Ellipsis, MessagesSquare, Minimize2, RotateCw, UserCog, Zap } from 'lucide-react'
import type { Chat, Session } from '@/api/types'
import { useSleepSettings, useUser } from '@/api/hooks'
import { Logins } from '@/components/chat/Logins'
import { AccessSummary, HostFacts, PacksRow, PullRequestList, SectionHead, SleepControls, Sparkline } from '@/components/chat/ContextDrawer'
import { useCompactAction, useContextTurns, useHostActions } from '@/components/chat/chatActions'
import { RestartPrompt } from '@/components/chat/RestartPrompt'
import { ReassignPicker } from '@/components/shared/ReassignPicker'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { contextTokens, goneLabel, type ChatHostGone } from '@/lib/chat'
import type { ChatDetailsProps } from '@/lib/layoutParts'
import { formatElapsed, formatTokens, isFuture, timeAgo, timeUntil } from '@/lib/format'
import { PHASE_LABEL, isOwnChat, isWorking } from '@/lib/sessions'
import { chatSlot, hasPullRequestStageTab } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { cn } from '@/lib/utils'
import { word } from '@/lib/wording'

export function TideDetails({ chat, session, gone }: ChatDetailsProps) {
  const sessionKey = chat.sessionKey ?? ''
  const sections = chatSlot('ChatDrawerSection')
  const hasPRView = hasPullRequestStageTab()
  return (
    <div className="divide-y divide-border-hairline type-ui [&>*]:px-4 [&>*]:py-3.5 [&>*:empty]:hidden">
      <div>
        <AccessSummary chat={chat} />
      </div>
      {gone ? <GoneVessel chat={chat} gone={gone} /> : <VesselCard chat={chat} session={session} />}
      {sections.map(({ id, Component }) => (
        <SlotBoundary key={id} moduleId={id} slot="ChatDrawerSection" resetKey={chat.id}>
          <Component chat={chat} session={session} sessionKey={sessionKey} gone={gone} />
        </SlotBoundary>
      ))}
      {sections.length === 0 && !hasPRView && (
        <div>
          <PullRequestList chat={chat} session={session} />
        </div>
      )}
      <Activity chat={chat} session={session} gone={gone} />
    </div>
  )
}

function useMinuteClock(): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30_000)
    return () => clearInterval(id)
  }, [])
  return now
}

function GoneVessel({ chat, gone }: { chat: Chat; gone: ChatHostGone }) {
  const vessel = chat.vessel || chat.hostVessel
  if (!vessel) return null
  return (
    <section>
      <div data-part="drawer-head" className="mb-2 flex items-center gap-2 text-text-faint">
        <h3 className="flex-none type-label">Vessel</h3>
        <span className="min-w-0 flex-1 truncate text-right type-code" title={vessel}>
          {vessel}
        </span>
      </div>
      <div className="flex items-center gap-2.5">
        <span className="grid size-[30px] flex-none place-items-center rounded-[9px] bg-surface-hover">
          <span className="size-2 rounded-full bg-text-faint" />
        </span>
        <div className="min-w-0">
          <b className="block type-body font-medium text-text-strong">{goneLabel(gone)}</b>
          <span className="block truncate type-meta text-text-faint">
            {gone === 'deleted' ? 'Its pod and workspace were torn down' : word('gone.detail')}
          </span>
        </div>
      </div>
    </section>
  )
}

function formatAgo(iso?: string): string {
  const ago = timeAgo(iso)
  if (!ago) return ''
  return ago === 'just now' ? ago : `${ago} ago`
}

function VesselCard({ chat, session }: { chat: Chat; session?: Session }) {
  const now = useMinuteClock()
  const sleep = useSleepSettings()
  const host = useHostActions(chat, session)
  const { data: me } = useUser()
  const { turns } = useContextTurns(chat.id)
  const vessel = host.vessel
  if (!vessel) return null
  const phase = session?.phase ?? 'Sleeping'
  const running = phase === 'Running'
  const working = !!session && isWorking(session, chat.id)
  const lastTurn = turns[turns.length - 1]
  const pinned = session?.keepWarm || isFuture(session?.keepWarmUntil)
  const owner = session?.ownerEmail && session.ownerEmail.toLowerCase() !== (me?.email ?? '').toLowerCase()
  return (
    <section>
      <div data-part="drawer-head" className="mb-2 flex items-center gap-2 text-text-faint">
        <h3 className="flex-none type-label">Vessel</h3>
        <span className="min-w-0 flex-1 truncate text-right type-code" title={vessel}>
          {vessel}
        </span>
        {!chat.viewOnly && <HostMenu chat={chat} session={session} host={host} />}
      </div>
      <RestartPrompt guard={host.guard} className="mb-2.5" />
      <div className="mb-2.5 flex items-center gap-2.5">
        <span className="grid size-[30px] flex-none place-items-center rounded-[9px] bg-accent-live/12">
          <span
            className={cn(
              'size-2 rounded-full',
              running ? 'bg-accent-live' : phase === 'Failed' ? 'bg-status-failed' : 'bg-text-faint',
              working && 'animate-pulse',
            )}
          />
        </span>
        <div className="min-w-0">
          <b className="block type-body font-medium text-text-strong">{working ? 'Working' : PHASE_LABEL[phase]}</b>
          <span className="block truncate type-meta text-text-faint">
            {host.machineLabel}
            {!isOwnChat(chat, session) && ' · shared vessel'}
          </span>
        </div>
      </div>
      {running && session?.startTime && <Uptime since={session.startTime} />}
      <Fact
        label={running ? word('sleep.in') : PHASE_LABEL.Sleeping}
        value={
          chat.viewOnly ? (
            sleepsIn(session, now)
          ) : (
            <Popover>
              <PopoverTrigger asChild>
                <button type="button" title="Idle timeout and extensions" className={editable}>
                  {sleepsIn(session, now)}
                </button>
              </PopoverTrigger>
              <PopoverContent align="end" className="w-64 space-y-2 p-3 type-ui">
                <SleepControls vessel={vessel} session={session} />
              </PopoverContent>
            </Popover>
          )
        }
      />
      {lastTurn && <Fact label="Context" value={`${formatTokens(contextTokens(lastTurn))} tokens`} />}
      <HostFacts chat={chat} session={session} vessel={vessel} Line={Fact} />
      <Logins chat={chat} session={session} vessel={vessel} className="mt-1" />
      {owner && <Fact label="Owner" value={session?.ownerName || session?.ownerEmail || ''} />}
      {session?.packs && (
        <div className="space-y-1 py-1 [&_span.text-text-faint]:text-text-faint">
          <PacksRow vessel={vessel} packs={session.packs} readOnly={chat.viewOnly} session={session} chat={chat} />
        </div>
      )}
      {!chat.viewOnly && (
        <div className="mt-2.5 flex gap-1.5">
          <button
            type="button"
            onClick={() => sleep.mutate({ vessel, extendHours: 1 })}
            disabled={sleep.isPending || !!session?.keepWarm}
            title={running ? word('pin.extend', 'one more hour') : word('pin.wakeTitle')}
            className={ghost}
          >
            <Zap size={13} /> {pinned ? '+1h' : running ? word('pin.keep') : word('pin.wake')}
          </button>
        </div>
      )}
    </section>
  )
}

function HostMenu({ chat, session, host }: { chat: Chat; session?: Session; host: ReturnType<typeof useHostActions> }) {
  const { data: me } = useUser()
  const canTransfer = !chat.viewOnly && !chat.ownerEmail && !!chat.vessel && isOwnChat(chat, session)
  const [open, setOpen] = useState(false)
  const closing = (run: () => void) => () => {
    run()
    setOpen(false)
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button type="button" aria-label="Vessel actions" title="Vessel actions" className="-my-1 flex-none rounded-md p-1 text-text-muted hover:bg-surface-hover hover:text-text-strong">
          <Ellipsis size={15} />
        </button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-56 p-1 type-ui">
        <MenuItem onClick={host.newChat.run} disabled={host.newChat.pending} icon={<MessagesSquare size={14} />}>
          New chat on this vessel
        </MenuItem>
        {host.restart.available && (
          <MenuItem onClick={closing(host.restart.run)} disabled={host.restart.pending} icon={<RotateCw size={14} />}>
            Restart pod
          </MenuItem>
        )}
        {host.restartAs.targets.map((m) => (
          <MenuItem key={m.name} onClick={closing(() => host.restartAs.run(m.name))} disabled={host.restartAs.pending} icon={<Cpu size={14} />}>
            Restart as {m.label}
          </MenuItem>
        ))}
        {canTransfer && (
          <ReassignPicker name={chat.vessel ?? null} currentEmail={me?.email} align="end">
            <MenuItem icon={<UserCog size={14} />}>Transfer ownership…</MenuItem>
          </ReassignPicker>
        )}
      </PopoverContent>
    </Popover>
  )
}

function MenuItem({ icon, children, ...props }: React.ButtonHTMLAttributes<HTMLButtonElement> & { icon: React.ReactNode }) {
  return (
    <button
      type="button"
      {...props}
      className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-text-body hover:bg-surface-hover hover:text-text-strong disabled:opacity-50"
    >
      <span className="flex-none text-text-faint">{icon}</span>
      {children}
    </button>
  )
}

const editable = 'rounded px-1 -mx-1 underline decoration-dotted underline-offset-2 hover:bg-surface-hover'

const ghost =
  'flex flex-1 items-center justify-center gap-1.5 rounded-lg border border-border-hairline bg-surface-card px-2 py-1.5 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong disabled:opacity-50'

function sleepsIn(session: Session | undefined, now: number): string {
  if (!session || session.phase === 'Sleeping') return formatAgo(session?.lastActive) || '—'
  if (session.keepWarm) return 'pinned'
  if (isFuture(session.keepWarmUntil)) return `pinned ${timeUntil(session.keepWarmUntil)}`
  if (!session.idleTimeoutMinutes || !session.lastActive) return '—'
  const left = Date.parse(session.lastActive) + session.idleTimeoutMinutes * 60_000 - now
  return left > 0 ? formatElapsed(left).replace(/ \d+s$/, '') : 'soon'
}

// Owns its 1s tick so only this row repaints instead of the whole vessel card.
function Uptime({ since }: { since: string }) {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(id)
  }, [])
  return <Fact label="Uptime" value={formatElapsed(now - Date.parse(since))} />
}

function Fact({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="flex h-6 items-center justify-between gap-3 text-text-faint">
      <span className="flex-none">{label}</span>
      <b className="min-w-0 truncate font-medium tabular-nums text-text-strong">{value}</b>
    </div>
  )
}

function Activity({ chat, session, gone }: { chat: Chat; session?: Session; gone?: ChatHostGone }) {
  const { turns, hasOlder } = useContextTurns(chat.id)
  const vessel = session?.name || chat.vessel
  const compact = useCompactAction(vessel, chat)
  if (turns.length < 2) return null
  const series = turns.map(contextTokens)
  const canCompact = !chat.viewOnly && !gone && !!vessel && session?.phase === 'Running'
  return (
    <section>
      <SectionHead title="Activity" meta={hasOlder ? 'recent turns' : 'context per turn'} />
      <Sparkline values={series} color="var(--accent-live)" className="h-11 bg-transparent" />
      <div className="mt-1 flex items-center justify-between type-meta text-text-faint">
        <span>{formatAgo(turns[0].createdAt) || `${turns.length} turns`}</span>
        <span>peak {formatTokens(Math.max(...series))}</span>
        {canCompact ? (
          <button
            type="button"
            onClick={compact.run}
            disabled={compact.pending}
            title="Summarize the conversation so far to free context"
            className="inline-flex items-center gap-1 hover:text-text-strong disabled:opacity-50"
          >
            <Minimize2 size={10} /> {compact.queued ? 'queued' : 'compact'}
          </button>
        ) : (
          <span>now</span>
        )}
      </div>
    </section>
  )
}
