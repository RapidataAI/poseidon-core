import { useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { ArrowRightLeft, FileText, History, Plus } from 'lucide-react'
import { ApiError } from '@/api/client'
import { useMoveSkill, usePackChanges, usePackFile, usePackRevisions, usePacks, useRevertPack, useSavePackFile } from '@/api/hooks'
import type { PackEntry, PackRule, PackSkill } from '@/api/types'
import { FileDiff } from '@/components/FileDiff'
import { PackProposalDecision } from '@/components/PackProposalDecision'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'

const SLUG = /^[a-z0-9][a-z0-9-]*$/

function packLabel(p: PackEntry): string {
  if (p.scope === 'platform') return 'Platform'
  if (p.scope === 'user') return 'Personal'
  const short = p.name.replace(/^org\//, '')
  return short.charAt(0).toUpperCase() + short.slice(1)
}

function shortPack(name: string): string {
  if (name === 'platform') return 'Platform'
  if (name.startsWith('user/')) return 'your personal'
  return name.replace(/^org\//, '')
}

// ShadowTag says what the layering does to a skill: replaces a broader copy, is replaced by a
// more specific one, or is ignored because platform keeps its own.
function ShadowTag({ skill }: { skill: PackSkill }) {
  const tags: { text: string; tone: 'warn' | 'muted' | 'bad' }[] = []
  if (skill.ignoredFor) tags.push({ text: `ignored: ${shortPack(skill.ignoredFor)} keeps its own`, tone: 'bad' })
  if (skill.overriddenBy) tags.push({ text: `replaced by ${shortPack(skill.overriddenBy)} copy`, tone: 'muted' })
  if (skill.overrides) tags.push({ text: `replaces ${shortPack(skill.overrides)} copy`, tone: 'warn' })
  const tone = { warn: 'bg-amber-500/15 text-amber-700 dark:text-amber-300', muted: 'bg-surface-inset text-text-muted', bad: 'bg-red-500/15 text-status-failed' }
  return (
    <>
      {tags.map((t) => (
        <span key={t.text} className={`rounded px-1.5 py-px type-meta ${tone[t.tone]}`}>
          {t.text}
        </span>
      ))}
    </>
  )
}

function ruleTag(r: PackRule): string {
  if (r.replacedBy) return `replaced by ${shortPack(r.replacedBy)} copy`
  return r.scoped ? 'scoped' : 'always loaded'
}

function errorText(e: Error, fallback: string): string {
  return e instanceof ApiError ? e.message : fallback
}

// PackFiles is one pack's own files on its layer page: rules, skills, and every edit to them.
// ?history=<pack>&rev=<n> opens that pack's history at the revision a link names.
export function PackFiles({ pack: p }: { pack: PackEntry }) {
  const { data } = usePacks()
  const [editing, setEditing] = useState<string | null | undefined>(undefined)
  const [newSkill, setNewSkill] = useState(false)
  const [params, setParams] = useSearchParams()
  const linked = params.get('history') === p.name
  const [history, setHistory] = useState(linked)
  const [moving, setMoving] = useState<string | null>(null)
  const packs = data?.packs ?? []

  return (
    <div className="flex flex-col gap-2">
      {p.readOnly && (
        <p className="flex flex-wrap items-center gap-x-2 type-meta text-text-muted">
          Ships with Poseidon and can't be shadowed: change it by pull request to <span className="type-code">packs/platform</span> or <span className="type-code">packs/modules</span>.
        </p>
      )}
      <ul className="flex flex-col gap-1 rounded-lg border border-border-hairline p-3">
        {p.rules.length + p.skills.length === 0 && (
          <li className="type-body text-text-muted">{p.scope === 'user' ? 'Empty: add a skill only you load.' : 'No skills yet.'}</li>
        )}
        {p.rules.map((r) => (
          <li key={r.path} className={r.replacedBy ? 'opacity-60' : undefined}>
            <FileLink label={`rules/${r.name}.md`} tag={ruleTag(r)} onOpen={() => setEditing(r.path)} />
          </li>
        ))}
        {p.skills.map((sk) => (
          <li key={sk.path} className="group">
            <div className="flex items-center gap-2">
              <FileLink label={sk.name} onOpen={() => setEditing(sk.path)} />
              <ShadowTag skill={sk} />
              {!p.readOnly && (
                <button
                  type="button"
                  className="flex items-center gap-1 type-meta text-text-faint opacity-0 hover:text-primary focus:opacity-100 group-hover:opacity-100"
                  onClick={() => setMoving(sk.name)}
                  aria-label={`Move ${sk.name}`}
                >
                  <ArrowRightLeft size={11} /> move to…
                </button>
              )}
            </div>
            <p className="line-clamp-2 pl-5 type-meta text-text-muted">{sk.description}</p>
          </li>
        ))}
      </ul>
      {!p.readOnly && (
        <div className="flex flex-wrap gap-2">
          <Button size="xs" variant="outline" onClick={() => setNewSkill(true)}>
            <Plus /> New skill
          </Button>
          <Button size="xs" variant="ghost" onClick={() => setEditing(null)}>
            <FileText /> New file
          </Button>
          <Button size="xs" variant="ghost" onClick={() => setHistory(true)}>
            <History /> History{p.rev > 0 && ` · rev ${p.rev}`}
          </Button>
        </div>
      )}

      {editing !== undefined && <FileEditor pack={p.name} path={editing} rev={p.rev} readOnly={!!p.readOnly} onClose={() => setEditing(undefined)} />}
      {newSkill && <NewSkillDialog pack={p} existing={p.skills.map((s) => s.name)} onClose={() => setNewSkill(false)} />}
      {history && (
        <HistoryDialog
          pack={p.name}
          rev={p.rev}
          initialRev={linked ? Number(params.get('rev')) || null : null}
          onClose={() => {
            setHistory(false)
            if (params.has('history')) setParams({}, { replace: true })
          }}
        />
      )}
      {moving && (
        <MoveDialog from={p} skill={moving} targets={packs.filter((x) => !x.readOnly && x.name !== p.name)} onClose={() => setMoving(null)} />
      )}
    </div>
  )
}

function FileLink({ label, tag, onOpen }: { label: string; tag?: string; onOpen: () => void }) {
  return (
    <button type="button" onClick={onOpen} className="flex items-center gap-1.5 text-text-body hover:text-primary">
      <FileText size={12} className="flex-none text-text-muted" />
      <span className="type-code">{label}</span>
      {tag && <span className="type-meta text-text-faint">· {tag}</span>}
    </button>
  )
}

// FileEditor edits one pack file, or creates one when path is null. Every save is a revision
// on top of rev; a 409 means someone published first, and "Load newest" shows their version.
function FileEditor({
  pack,
  path,
  rev,
  readOnly,
  onClose,
}: {
  pack: string
  path: string | null
  rev: number
  readOnly: boolean
  onClose: () => void
}) {
  const file = usePackFile(pack, path)
  const save = useSavePackFile()
  const [newPath, setNewPath] = useState('rules/notes.md')
  const [draft, setDraft] = useState<string | null>(path === null ? '' : null)
  const [message, setMessage] = useState('')
  const [error, setError] = useState<string | null>(null)
  const loaded = file.data?.content
  const content = draft ?? loaded ?? ''

  const target = path ?? newPath.trim()
  const dirty = path === null || content !== loaded
  function publish(next: string | null) {
    setError(null)
    save.mutate(
      { pack, path: target, content: next, baseRev: rev, message: message.trim() },
      { onSuccess: onClose, onError: (e) => setError(errorText(e, 'Save failed. Please try again.')) },
    )
  }
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-hidden sm:max-w-[820px]">
        <DialogHeader>
          <DialogTitle className="truncate type-code">
            {pack}/{path ?? ''}
          </DialogTitle>
        </DialogHeader>
        {path === null && <Input value={newPath} className="type-code" onChange={(e) => setNewPath(e.target.value)} />}
        {file.isLoading ? (
          <p className="type-body text-text-muted">Loading…</p>
        ) : file.error ? (
          <p className="type-body text-status-failed">Could not load this file.</p>
        ) : (
          <textarea
            aria-label="File content"
            value={content}
            readOnly={readOnly}
            spellCheck={false}
            onChange={(e) => setDraft(e.target.value)}
            className="scroll h-[55vh] w-full resize-none rounded-md border border-border-hairline bg-surface-inset p-3 type-code text-text-body"
          />
        )}
        {readOnly ? (
          <p className="type-meta text-text-muted">Read only: the platform pack changes by pull request.</p>
        ) : (
          <>
            <Input value={message} placeholder="What changed (optional)" onChange={(e) => setMessage(e.target.value)} />
            {error && (
              <p className="flex items-center gap-2 type-meta text-status-failed">
                {error}
                {save.error instanceof ApiError && save.error.status === 409 && path !== null && (
                  <Button size="xs" variant="outline" onClick={() => void file.refetch().then(() => setDraft(null))}>
                    Load newest
                  </Button>
                )}
              </p>
            )}
            <div className="flex items-center justify-between gap-2">
              <p className="type-meta text-text-muted">Reaches new sessions, and running ones when they restart.</p>
              <div className="flex gap-2">
                {path !== null && (
                  <Button size="sm" variant="ghost" disabled={save.isPending} onClick={() => confirm(`Delete ${path}?`) && publish(null)}>
                    Delete
                  </Button>
                )}
                <Button size="sm" disabled={save.isPending || !dirty || !target} onClick={() => publish(content)}>
                  {save.isPending ? 'Publishing…' : 'Publish'}
                </Button>
              </div>
            </div>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

// NewSkillDialog writes skills/<name>/SKILL.md with the frontmatter the catalog routes on.
function NewSkillDialog({ pack, existing, onClose }: { pack: PackEntry; existing: string[]; onClose: () => void }) {
  const save = useSavePackFile()
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [body, setBody] = useState('# \n\n1. ')
  const [error, setError] = useState<string | null>(null)
  const n = name.trim().toLowerCase()
  const taken = existing.includes(n)
  const valid = SLUG.test(n) && !taken && description.trim() !== '' && !description.includes('\n')
  function publish() {
    setError(null)
    const content = `---\nname: ${n}\ndescription: ${description.trim()}\n---\n\n${body.trimEnd()}\n`
    save.mutate(
      { pack: pack.name, path: `skills/${n}/SKILL.md`, content, baseRev: pack.rev, message: `add ${n}` },
      { onSuccess: onClose, onError: (e) => setError(errorText(e, 'Save failed. Please try again.')) },
    )
  }
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-hidden sm:max-w-[720px]">
        <DialogHeader>
          <DialogTitle className="type-title">New skill in {packLabel(pack)}</DialogTitle>
        </DialogHeader>
        <label className="flex flex-col gap-1 type-meta text-text-muted">
          Name (lower-case letters, digits, dashes)
          <Input value={name} placeholder="billing-pacing" className="type-code" onChange={(e) => setName(e.target.value)} />
          {taken && <span className="text-status-failed">{packLabel(pack)} already has a skill called {n}.</span>}
        </label>
        <label className="flex flex-col gap-1 type-meta text-text-muted">
          When to use it: one line, what it does then "Use for …" with the phrases that should trigger it
          <Input
            value={description}
            placeholder='Check billing pacing. Use for "is spend pacing", "spend today".'
            onChange={(e) => setDescription(e.target.value)}
          />
        </label>
        <label className="flex flex-col gap-1 type-meta text-text-muted">
          Instructions
          <textarea
            aria-label="Skill body"
            value={body}
            spellCheck={false}
            onChange={(e) => setBody(e.target.value)}
            className="scroll h-[35vh] w-full resize-none rounded-md border border-border-hairline bg-surface-inset p-3 type-code text-text-body"
          />
        </label>
        {error && <p className="type-meta text-status-failed">{error}</p>}
        <div className="flex items-center justify-between gap-2">
          <p className="type-meta text-text-muted">
            {pack.scope === 'user' ? 'Only your new sessions load it.' : 'Loads in everyone\'s new sessions.'}
          </p>
          <Button size="sm" disabled={save.isPending || !valid} onClick={publish}>
            {save.isPending ? 'Publishing…' : 'Create skill'}
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}

// MoveDialog moves a skill into another pack, or copies it.
function MoveDialog({ from, skill, targets, onClose }: { from: PackEntry; skill: string; targets: PackEntry[]; onClose: () => void }) {
  const move = useMoveSkill()
  const [to, setTo] = useState(targets.find((t) => t.scope === 'user')?.name ?? targets[0]?.name ?? '')
  const [keep, setKeep] = useState(false)
  const target = targets.find((t) => t.name === to)
  const clash = !!target?.skills.some((s) => s.name === skill)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-[480px]">
        <DialogHeader>
          <DialogTitle className="type-title">
            {keep ? 'Copy' : 'Move'} {skill} from {packLabel(from)}
          </DialogTitle>
        </DialogHeader>
        <label className="flex flex-col gap-1 type-meta text-text-muted">
          To
          <select
            aria-label="Target pack"
            className="rounded-md border border-border-hairline bg-surface-card px-2 py-1.5 type-ui text-text-body"
            value={to}
            onChange={(e) => setTo(e.target.value)}
          >
            {targets.map((t) => (
              <option key={t.name} value={t.name}>
                {packLabel(t)} ({t.name})
              </option>
            ))}
          </select>
        </label>
        {clash && <p className="type-meta text-status-failed">{target && packLabel(target)} already has a skill called {skill}.</p>}
        <label className="flex items-center gap-2 type-ui text-text-body">
          <input type="checkbox" checked={keep} onChange={(e) => setKeep(e.target.checked)} />
          Keep it in {packLabel(from)} too
        </label>
        {move.error && <p className="type-meta text-status-failed">{errorText(move.error, 'Move failed. Please try again.')}</p>}
        <div className="flex justify-end gap-2">
          <Button size="sm" variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            size="sm"
            disabled={move.isPending || !target || clash}
            onClick={() =>
              target &&
              move.mutate({ pack: from.name, skill, to: target.name, keep, baseRev: from.rev, toBaseRev: target.rev }, { onSuccess: onClose })
            }
          >
            {move.isPending ? 'Working…' : keep ? 'Copy' : 'Move'}
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}

// HistoryDialog is a pack's changelog: revisions newest first, and what the selected one changed.
// Reverting publishes an old revision's files again as the newest one; a store that reverts its
// own way (memory) passes onRevert.
export function HistoryDialog({
  pack,
  rev,
  initialRev,
  onRevert,
  onClose,
}: {
  pack: string
  rev: number
  initialRev?: number | null
  onRevert?: { mutate: (rev: number) => void; isPending: boolean; error: Error | null }
  onClose: () => void
}) {
  const { data, error, isLoading } = usePackRevisions(pack)
  const packRevert = useRevertPack()
  const revert = onRevert ?? {
    mutate: (r: number) => packRevert.mutate({ pack, rev: r, baseRev: rev }),
    isPending: packRevert.isPending,
    error: packRevert.error,
  }
  const [picked, setPicked] = useState<number | null>(initialRev ?? null)
  const selected = picked ?? data?.[0]?.rev ?? null
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-hidden sm:max-w-[1100px]">
        <DialogHeader>
          <DialogTitle className="type-title">{pack} history</DialogTitle>
        </DialogHeader>
        {revert.error && <p className="type-meta text-status-failed">{revert.error.message}</p>}
        <div className="grid h-[72vh] grid-cols-[260px_1fr] gap-3">
          <div className="scroll divide-y divide-border-hairline overflow-auto rounded-md border border-border-hairline">
            {isLoading && <p className="p-3 type-body text-text-muted">Loading…</p>}
            {(error || data?.length === 0) && <p className="p-3 type-body text-text-muted">No revisions yet.</p>}
            {data?.map((r) => (
              <button
                key={r.rev}
                type="button"
                onClick={() => setPicked(r.rev)}
                className={`flex w-full flex-col items-start gap-0.5 p-2.5 text-left hover:bg-surface-inset ${r.rev === selected ? 'bg-surface-inset' : ''}`}
              >
                <span className="flex w-full items-center gap-2">
                  <span className="type-code text-text-muted">r{r.rev}</span>
                  {r.rev === rev && <span className="rounded bg-primary/15 px-1 type-meta text-primary">current</span>}
                  {r.state !== 'live' && <span className="rounded bg-surface-hover px-1 type-meta text-text-muted">{r.state}</span>}
                </span>
                <span className="line-clamp-2 type-ui text-text-body">{r.message || '(no message)'}</span>
                <span className="truncate type-meta text-text-muted">
                  {r.authorEmail}
                  {r.authorKind !== 'human' && ` · ${r.authorKind}`} · {new Date(r.createdAt).toLocaleString()}
                </span>
              </button>
            ))}
          </div>
          <div className="scroll min-w-0 overflow-auto">
            {selected !== null && (
              <RevisionChanges
                pack={pack}
                rev={selected}
                current={rev}
                reverting={revert.isPending}
                onRevert={(r) => revert.mutate(r)}
              />
            )}
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}

function RevisionChanges({
  pack,
  rev,
  current,
  reverting,
  onRevert,
}: {
  pack: string
  rev: number
  current: number
  reverting: boolean
  onRevert: (rev: number) => void
}) {
  const { data, error, isLoading } = usePackChanges(pack, rev)
  if (isLoading) return <p className="type-body text-text-muted">Loading…</p>
  if (error || !data) return <p className="type-body text-status-failed">Could not load this revision.</p>
  const parent = data.revision.parentRev
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0">
          <p className="type-heading text-text-strong">{data.revision.message || '(no message)'}</p>
          <p className="type-meta text-text-muted">
            r{rev} {parent ? `against r${parent}` : '(first revision)'} · {data.files.length} file{data.files.length === 1 ? '' : 's'} changed
          </p>
        </div>
        {rev !== current && data.revision.state === 'live' && (
          <Button size="xs" variant="outline" disabled={reverting} onClick={() => onRevert(rev)}>
            Revert to this
          </Button>
        )}
      </div>
      {data.revision.state !== 'live' && <PackProposalDecision revision={data.revision} canDecide={data.canDecide} />}
      {data.files.length === 0 && <p className="type-body text-text-muted">No file changes.</p>}
      {data.files.map((f) => (
        <FileDiff key={f.path} file={f} />
      ))}
    </div>
  )
}
