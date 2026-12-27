import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import {
  ArrowLeftRight,
  ChevronDown,
  ChevronRight,
  CircleCheck,
  CircleX,
  ExternalLink,
  GitPullRequest,
  Globe,
  HardDrive,
  History,
  KeyRound,
  Package,
  ShieldCheck,
  ShieldOff,
  Timer,
  TimerOff,
  Undo2,
  Zap,
  type LucideIcon,
} from 'lucide-react'
import type { Message, MessageAction } from '@/api/types'
import { usePackChanges } from '@/api/hooks'
import { clockTime } from '@/lib/format'
import { Markdown } from '@/components/Markdown'
import { FileDiff } from '@/components/FileDiff'
import { PackProposalDecision } from '@/components/PackProposalDecision'
import { cn } from '@/lib/utils'
import { MODULES, enabledModules } from '@/modules/registry'
import { SlotBoundary } from '@/modules/SlotBoundary'
import type { ActionNoteKind } from '@/modules/types'
import { layerSlug, packRevisionHref } from '@/lib/layers'

const CORE_ICONS: Record<string, LucideIcon> = {
  pack: Package,
  disk: HardDrive,
  port: Globe,
  secret: KeyRound,
  message: ArrowLeftRight,
  pr: GitPullRequest,
}

// Every compiled-in module, not only enabled ones: chat history outlives a module being
// switched off. Merged on first use into a null-prototype map to avoid prototype-key hits.
let icons: Record<string, LucideIcon> | undefined

function actionIcons(): Record<string, LucideIcon> {
  if (!icons) {
    icons = Object.create(null) as Record<string, LucideIcon>
    for (const m of MODULES) {
      for (const [k, v] of Object.entries(m.actionIcons ?? {})) icons[k] = v
    }
    for (const [k, v] of Object.entries(CORE_ICONS)) icons[k] = v
  }
  return icons
}

// A run's note takes its icon and tint from the outcome; a module's notes from its actionNotes.
const CORE_OUTCOMES: Record<string, ActionNoteKind> = {
  'run.approved': { icon: ShieldCheck, tint: 'text-status-done', title: 'Run approved' },
  'run.rejected': { icon: ShieldOff, tint: 'text-status-failed', title: 'Run rejected' },
  'run.expired': { icon: TimerOff, tint: 'text-text-muted', title: 'Run expired' },
  'run.withdrawn': { icon: Undo2, tint: 'text-text-muted', title: 'Run withdrawn' },
  'run.succeeded': { icon: CircleCheck, tint: 'text-status-done', title: 'Run finished' },
  'run.failed': { icon: CircleX, tint: 'text-status-failed', title: 'Run failed' },
  'pack.propose': { icon: Package, tint: 'text-status-waiting', title: 'Pack change proposed' },
  'pack.approved': { icon: ShieldCheck, tint: 'text-status-done', title: 'Pack proposal approved' },
  'pack.rejected': { icon: ShieldOff, tint: 'text-status-failed', title: 'Pack proposal rejected' },
  'pack.outdated': { icon: TimerOff, tint: 'text-text-muted', title: 'Pack proposal outdated' },
  'pack.withdrawn': { icon: Undo2, tint: 'text-text-muted', title: 'Pack proposal withdrawn' },
  'platform.limit-resume': { icon: Timer, tint: 'text-text-muted', title: 'Continues after the usage limit' },
}

let outcomes: Map<string, ActionNoteKind> | undefined

function noteKinds(): Map<string, ActionNoteKind> {
  if (!outcomes) {
    outcomes = new Map<string, ActionNoteKind>()
    for (const m of MODULES) {
      for (const [k, v] of Object.entries(m.actionNotes ?? {})) outcomes.set(k, v)
    }
    for (const [k, v] of Object.entries(CORE_OUTCOMES)) outcomes.set(k, v)
  }
  return outcomes
}

// Only an enabled module's note opens: its detail reads the module's routes.
let details: Map<string, { moduleId: string; detail: NonNullable<ActionNoteKind['detail']> }> | undefined

function noteDetails(): Map<string, { moduleId: string; detail: NonNullable<ActionNoteKind['detail']> }> {
  if (!details) {
    details = new Map()
    for (const m of enabledModules()) {
      for (const [kind, k] of Object.entries(m.actionNotes ?? {})) {
        if (k.detail) details.set(kind, { moduleId: m.id, detail: k.detail })
      }
    }
  }
  return details
}

function isSafeExternalUrl(to: string): boolean {
  try {
    const parsed = new URL(to)
    return parsed.protocol === 'http:' || parsed.protocol === 'https:'
  } catch {
    return false
  }
}

// The pack notes that name one revision, whose diff opens in place.
const REVISION_NOTES = new Set(['pack.publish', 'pack.propose', 'pack.approved'])

function actionLink(a: MessageAction | undefined): { to: string; label: string } | null {
  if (!a) return null
  if (REVISION_NOTES.has(a.kind) && a.pack && a.rev)
    return { to: packRevisionHref(a.pack, a.rev), label: 'Pack history' }
  if (a.kind.startsWith('pack.')) return { to: a.pack ? `/settings/${layerSlug(a.pack)}` : '/settings/sessions', label: 'Open in Settings' }
  return a.url ? { to: a.url, label: a.label || 'Open' } : null
}

// linkSubject turns the note's first bold or code span, the record it names, into a link to it.
function linkSubject(text: string, to: string): string {
  if (text.includes('](')) return text
  return text.replace(/\*\*[^*\n[\]]+\*\*|`[^`\n[\]]+`/, (m) => `[${m}](<${to}>)`)
}

// ActionNote is a change the agent made through the gateway, with the link to inspect it; a pack
// publish also expands into its diff in place.
export function ActionNote({ message }: { message: Message }) {
  const [open, setOpen] = useState(false)
  const action = message.action
  const ts = clockTime(message.createdAt)
  const outcome = action ? noteKinds().get(action.kind) : undefined
  const iconsMap = useMemo(() => actionIcons(), [])
  const prefix = action?.kind.split('.')[0] ?? ''
  const Icon = outcome?.icon ?? (Object.hasOwn(iconsMap, prefix) ? iconsMap[prefix] : undefined) ?? Zap
  const detailEntry = action?.ref ? noteDetails().get(action.kind) : undefined
  const detail = detailEntry?.detail
  const revision = action && REVISION_NOTES.has(action.kind) && action.pack && action.rev ? { pack: action.pack, rev: action.rev } : null
  const link = actionLink(action)
  const isInternalLink = !!link && /^\/(?![/\\])/.test(link.to)
  const isExternalLink = !!link && !isInternalLink && isSafeExternalUrl(link.to)
  const linkClass = 'inline-flex items-center gap-1 text-text-muted hover:text-text-strong hover:underline'
  return (
    <div className="flex gap-3">
      <span
        className={cn(
          'mt-0.5 flex size-6 flex-none items-center justify-center rounded-full bg-surface-hover',
          outcome?.tint ?? 'text-text-muted',
        )}
        title={outcome?.title ?? 'Change made by the agent'}
      >
        <Icon size={13} />
      </span>
      <div className="min-w-0 flex-1 pt-0.5">
        <div className="type-ui text-text-muted">
          <Markdown>{link && (isInternalLink || isExternalLink) ? linkSubject(message.text, link.to) : message.text}</Markdown>
        </div>
        <div className="mt-1 flex flex-wrap items-center gap-3 type-meta">
          {(revision || detail) && (
            <button
              type="button"
              onClick={() => setOpen(!open)}
              aria-expanded={open}
              className="inline-flex items-center gap-1 font-medium text-primary hover:underline"
            >
              {open ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
              {detail ? `${open ? 'Hide' : 'Show'} ${detail.noun}` : open ? 'Hide diff' : 'Show diff'}
            </button>
          )}
          {link &&
            (isInternalLink ? (
              <Link to={link.to} className={linkClass}>
                {revision ? <History size={12} /> : null}
                {link.label}
              </Link>
            ) : isExternalLink ? (
              <a href={link.to} target="_blank" rel="noreferrer noopener" className={linkClass}>
                {link.label}
                <ExternalLink size={11} />
              </a>
            ) : null)}
          {ts && <span className="tabular-nums text-text-faint">{ts}</span>}
        </div>
        {revision && action?.kind === 'pack.propose' && <ProposalState pack={revision.pack} rev={revision.rev} />}
        {revision && open && <RevisionDiff pack={revision.pack} rev={revision.rev} />}
        {detail && detailEntry && action && open && (
          <SlotBoundary moduleId={detailEntry.moduleId} slot="ActionNoteDetail" resetKey={action.ref}>
            <detail.Component action={action} />
          </SlotBoundary>
        )}
      </div>
    </div>
  )
}

function ProposalState({ pack, rev }: { pack: string; rev: number }) {
  const { data } = usePackChanges(pack, rev)
  return data ? <PackProposalDecision revision={data.revision} canDecide={data.canDecide} /> : null
}

function RevisionDiff({ pack, rev }: { pack: string; rev: number }) {
  const { data, error, isLoading } = usePackChanges(pack, rev)
  if (isLoading) return <p className="mt-2 type-meta text-text-muted">Loading diff…</p>
  if (error || !data) return <p className="mt-2 type-meta text-status-failed">Could not load this revision.</p>
  return (
    <div className="mt-2 flex max-w-full flex-col gap-2">
      {data.files.length === 0 && <p className="type-meta text-text-muted">No file changes.</p>}
      {data.files.map((f) => (
        <FileDiff key={f.path} file={f} />
      ))}
    </div>
  )
}
