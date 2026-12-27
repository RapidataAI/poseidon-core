import { useRef, useState } from 'react'
import {
  Bot,
  Check,
  ChevronRight,
  Circle,
  CircleDot,
  Download,
  FilePen,
  FilePlus,
  FileText,
  FolderSearch,
  Globe,
  GitPullRequest,
  ListChecks,
  Plug,
  Search,
  SquareTerminal,
  Wrench,
  type LucideIcon,
} from 'lucide-react'
import { useToolEventDetail } from '@/api/hooks'
import type { PlanItem, ToolEvent } from '@/api/types'
import { CodeDiff } from '@/components/CodeDiff'
import { CursorHint } from '@/components/chat/ModeLine'
import { clockTime, formatElapsed, formatToolDuration } from '@/lib/format'
import { flash, useKeyCommand } from '@/lib/keymap'
import { cn } from '@/lib/utils'

const VERB_ICONS: Record<string, LucideIcon> = {
  Read: FileText,
  Search: Search,
  Find: FolderSearch,
  Edit: FilePen,
  Write: FilePlus,
  Run: SquareTerminal,
  Open: GitPullRequest,
  Clone: Download,
  Fetch: Globe,
  'Search web': Globe,
  Delegate: Bot,
  Plan: ListChecks,
  Call: Plug,
}

// Past this many calls a turn's table shows its latest few until expanded.
const FOLDED = 6

const SHELL_VERBS = new Set(['Run', 'Open', 'Clone'])

// A call that ran this long reads a shade stronger than the quick ones around it.
const SLOW_MS = 30_000

// WhatIDid is one turn's tool calls as a table: what the agent did, to what, and what came of it.
// A finished turn folds into one bar until opened; a step opens to the whole call, read when opened.
export function WhatIDid({ chatId, events, live = false }: { chatId: string; events: ToolEvent[]; live?: boolean }) {
  const [open, setOpen] = useState(false)
  // A stop of the message cursor (lib/cursor): o and y act on it while it has focus.
  const ref = useRef<HTMLDivElement>(null)
  const focused = () => !!ref.current && document.activeElement === ref.current
  useKeyCommand('message.open', () => {
    if (!focused()) return false
    if (!live || events.length > FOLDED) setOpen((v) => !v)
    else flash('Every step is already showing')
  })
  useKeyCommand('copy', () => {
    if (!focused()) return false
    const text = events.map((e) => [...(e.summary ? [e.summary] : [e.verb, e.target]), e.result].filter(Boolean).join(' ')).join('\n')
    void navigator.clipboard?.writeText(text).then(() => flash('Copied the steps'))
  })
  if (events.length === 0) return null
  const span = new Date(events.at(-1)!.at).getTime() - new Date(events[0].at).getTime()
  const frame = cn(
    'group/msg relative rounded-xl border border-border-hairline bg-surface-card outline-none focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:ring-offset-4 focus-visible:ring-offset-surface-app',
    !live && !open && 'w-fit max-w-full',
  )
  if (!live && !open) {
    return (
      <div ref={ref} data-part="what-i-did" data-cursor="steps" tabIndex={-1} className={frame}>
        <CursorHint hints={[[['message.open'], 'open'], [['copy'], 'copy']]} />
        <CallsBar events={events} span={span} onOpen={() => setOpen(true)} />
      </div>
    )
  }
  const shown = open || events.length <= FOLDED ? events : events.slice(-FOLDED + 1)
  const hidden = events.length - shown.length
  return (
    <div ref={ref} data-part="what-i-did" data-cursor="steps" tabIndex={-1} className={frame}>
      <CursorHint hints={live ? undefined : [[['message.open'], 'fold'], [['copy'], 'copy']]} />
      <div className="overflow-hidden rounded-[inherit]">
        <div className="flex items-center gap-2 border-b border-border-hairline px-3 py-2 type-ui">
          <span className="font-semibold text-text-strong">What I did</span>
          <span className="type-meta text-text-faint">
            · {events.length} {events.length === 1 ? 'step' : 'steps'}
            {span >= 60_000 ? ` · ${formatElapsed(span)}` : ''}
          </span>
          <span className="flex-1" />
          {!live ? (
            <button type="button" onClick={() => setOpen(false)} className="type-ui text-text-muted hover:text-text-strong">
              Fold
            </button>
          ) : (
            events.length > FOLDED && (
              <button type="button" onClick={() => setOpen((v) => !v)} className="type-ui text-text-muted hover:text-text-strong">
                {open ? 'Show fewer' : `Show all ${events.length}`}
              </button>
            )
          )}
        </div>
        {hidden > 0 && <div className="border-b border-border-hairline px-3 py-1 type-meta text-text-faint">{hidden} earlier…</div>}
        <ol className="divide-y divide-border-hairline">
          {shown.map((e) => (
            <Step key={e.id} chatId={chatId} event={e} n={events.indexOf(e) + 1} />
          ))}
        </ol>
      </div>
    </div>
  )
}

// CallsBar is a finished turn's calls as one line: how many, how long, and what kinds.
function CallsBar({ events, span, onOpen }: { events: ToolEvent[]; span: number; onOpen: () => void }) {
  const failed = events.filter((e) => e.outcome === 'failed').length
  const counts = new Map<string, number>()
  for (const e of events) counts.set(e.verb, (counts.get(e.verb) ?? 0) + 1)
  const kinds = [...counts].sort((a, b) => b[1] - a[1]).slice(0, 4)
  return (
    <button
      type="button"
      onClick={onOpen}
      aria-expanded={false}
      className="flex max-w-full items-center gap-2 rounded-[inherit] px-2.5 py-1 text-left type-ui text-text-muted hover:bg-surface-hover hover:text-text-strong"
    >
      <ChevronRight size={13} aria-hidden className="flex-none text-text-faint" />
      <Wrench size={13} aria-hidden className="flex-none text-text-faint" />
      <span className="flex-none font-medium">
        {events.length} tool {events.length === 1 ? 'call' : 'calls'}
      </span>
      {span >= 1_000 && <span className="flex-none type-meta text-text-faint">· {formatElapsed(span)}</span>}
      {failed > 0 && <span className="flex-none text-status-failed">· {failed} failed</span>}
      <span className="flex min-w-0 items-center gap-2 truncate text-text-faint max-sm:hidden">
        {kinds.map(([verb, n]) => {
          const Icon = VERB_ICONS[verb] ?? Wrench
          return (
            <span key={verb} className="flex flex-none items-center gap-1" title={`${verb} ×${n}`}>
              <Icon size={12} aria-hidden />
              {n}
            </span>
          )
        })}
      </span>
    </button>
  )
}

function Step({ chatId, event: e, n }: { chatId: string; event: ToolEvent; n: number }) {
  const [open, setOpen] = useState(false)
  const openable = !!e.hasDetail || !!e.plan?.length
  const Icon = VERB_ICONS[e.verb] ?? Wrench
  const mono = e.verb === 'Run' || e.verb === 'Read' || e.verb === 'Edit' || e.verb === 'Write' || e.verb === 'Search' || e.verb === 'Find'
  const row = (
    <>
      <span className="w-5 flex-none type-meta text-text-faint">{String(n).padStart(2, '0')}</span>
      {e.summary ? (
        <span className="flex min-w-0 flex-1 items-center gap-1.5 text-text-strong" title={e.target}>
          <Icon size={14} className="flex-none text-text-muted" />
          <span className="truncate">{e.summary}</span>
        </span>
      ) : (
        <>
          <span className="flex w-[84px] flex-none items-center gap-1.5 font-medium text-text-strong">
            <Icon size={14} className="flex-none text-text-muted" />
            <span className="truncate">{e.verb}</span>
          </span>
          <span
            className={cn('min-w-0 flex-1 truncate', mono ? 'type-code text-text-body' : 'text-text-body')}
            title={e.target}
          >
            {e.target}
          </span>
        </>
      )}
      {e.result && (
        <span
          className={cn(
            'max-w-[35%] flex-none truncate type-meta',
            e.outcome === 'failed' ? 'text-status-failed' : e.outcome === 'ok' ? 'text-status-done' : 'text-text-muted',
          )}
          title={e.result}
        >
          {e.additions || e.deletions ? <Diffstat additions={e.additions ?? 0} deletions={e.deletions ?? 0} /> : e.result}
        </span>
      )}
      <span
        data-part="tool-duration"
        className={cn(
          'w-12 flex-none text-right type-meta max-sm:hidden',
          (e.durationMs ?? 0) >= SLOW_MS ? 'text-text-muted' : 'text-text-faint',
        )}
        title={e.durationMs ? `Took ${e.durationMs.toLocaleString()} ms` : undefined}
      >
        {e.durationMs ? formatToolDuration(e.durationMs) : ''}
      </span>
      <time className="w-14 flex-none text-right type-meta text-text-faint max-sm:hidden" dateTime={e.at}>
        {clockTime(e.at)}
      </time>
      <ChevronRight
        size={13}
        aria-hidden
        className={cn('flex-none text-text-faint transition-transform', open && 'rotate-90', !openable && 'invisible')}
      />
    </>
  )
  const rowClass = 'flex w-full items-center gap-2.5 px-3 py-1.5 text-left type-ui'
  return (
    <li>
      {openable ? (
        <button type="button" onClick={() => setOpen((v) => !v)} aria-expanded={open} className={cn(rowClass, 'hover:bg-surface-hover')}>
          {row}
        </button>
      ) : (
        <div className={rowClass}>{row}</div>
      )}
      {open && <StepDetail chatId={chatId} event={e} />}
    </li>
  )
}

function StepDetail({ chatId, event: e }: { chatId: string; event: ToolEvent }) {
  const { data, isLoading, error } = useToolEventDetail(chatId, e.id, !!e.hasDetail)
  return (
    <div data-part="tool-detail" className="flex flex-col gap-2.5 border-t border-border-hairline bg-surface-inset px-3 py-2.5">
      {e.durationMs ? <p className="type-meta text-text-faint sm:hidden">Ran for {formatToolDuration(e.durationMs)}</p> : null}
      {e.plan?.length ? <Plan items={e.plan} /> : null}
      {e.hasDetail &&
        (isLoading ? (
          <p className="type-meta text-text-muted">Loading…</p>
        ) : error || !data ? (
          <p className="type-meta text-status-failed">Could not load this step.</p>
        ) : (
          <>
            {data.input && <Block label={SHELL_VERBS.has(e.verb) ? 'Command' : 'Input'} text={data.input} />}
            {data.diff?.length ? <CodeDiff path={e.target} lines={data.diff} /> : null}
            {data.output && <Block label="Output" text={data.output} />}
          </>
        ))}
    </div>
  )
}

function Block({ label, text }: { label: string; text: string }) {
  return (
    <div className="min-w-0">
      <div className="mb-1 type-label text-text-faint">{label}</div>
      <pre data-zoom-code className="max-h-72 overflow-auto rounded-md border border-border-hairline bg-surface-card px-2.5 py-2 type-code whitespace-pre-wrap text-text-body [overflow-wrap:anywhere]">
        {text}
      </pre>
    </div>
  )
}

const PLAN_ICONS = { completed: Check, in_progress: CircleDot, pending: Circle }

function Plan({ items }: { items: PlanItem[] }) {
  return (
    <ol className="flex flex-col gap-1 type-ui">
      {items.map((p, i) => {
        const Mark = PLAN_ICONS[p.status] ?? Circle
        return (
          <li key={i} className="flex items-start gap-2">
            <Mark
              size={13}
              className={cn('mt-0.5 flex-none', p.status === 'completed' ? 'text-status-done' : p.status === 'in_progress' ? 'text-status-running' : 'text-text-faint')}
            />
            <span className={p.status === 'completed' ? 'text-text-muted' : 'text-text-body'}>{p.text}</span>
          </li>
        )
      })}
    </ol>
  )
}

function Diffstat({ additions, deletions }: { additions: number; deletions: number }) {
  return (
    <>
      <span className="text-status-done">+{additions}</span>
      {deletions > 0 && <span className="text-status-failed"> −{deletions}</span>}
    </>
  )
}
