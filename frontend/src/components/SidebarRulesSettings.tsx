import { useState } from 'react'
import { ChevronRight, TriangleAlert } from 'lucide-react'
import { useSaveSidebarRules, useSidebarPreview, useSidebarRules } from '@/api/hooks'
import type { SidebarResponse } from '@/api/types'
import { Button } from '@/components/ui/button'
import { useDebounced } from '@/lib/useDebounced'
import { cn } from '@/lib/utils'

const tz = (() => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone
  } catch {
    return ''
  }
})()

const EXAMPLE = `# A section of your own, right under Needs you:
section backend "Backend PRs"
  when "acme/backend" in pr.repo and not done

# Asks on chats you haven't shared, in a section of their own.
section stale-asks "Asks waiting over 2 weeks"
  when needs_you and not shared`

// SidebarRulesSettings edits the reader's own layer of sidebar rules: its warnings and the sidebar it
// draws update as they type, and nothing changes until they save.
export function SidebarRulesSettings() {
  const { data: saved, isLoading } = useSidebarRules()
  const [draft, setDraft] = useState<string>()
  const src = draft ?? saved?.src ?? ''
  const settled = useDebounced(src, 400)
  const { data: checked, isFetching } = useSidebarPreview(saved ? settled : undefined, tz)
  const save = useSaveSidebarRules()
  const dirty = !!saved && src !== saved.src
  const warnings = checked?.warnings ?? saved?.warnings ?? []
  if (isLoading) return <p className="type-meta text-text-faint">Loading your rules…</p>
  return (
    <div className="flex flex-col gap-3">
      <textarea
        value={src}
        onChange={(e) => setDraft(e.target.value)}
        placeholder={EXAMPLE}
        spellCheck={false}
        aria-label="Your sidebar rules"
        rows={14}
        className="w-full resize-y rounded-lg border border-border-hairline bg-surface-inset p-3 type-code text-text-strong placeholder:text-text-faint focus:border-border-focus focus:outline-none"
      />
      <div className="flex items-center gap-2">
        <Button size="sm" disabled={!dirty || save.isPending} onClick={() => save.mutate(src, { onSuccess: () => setDraft(undefined) })}>
          {save.isPending ? 'Saving…' : 'Save'}
        </Button>
        {dirty && (
          <Button size="sm" variant="ghost" onClick={() => setDraft(undefined)}>
            Discard
          </Button>
        )}
        <span className="type-meta text-text-faint">{isFetching || settled !== src ? 'Checking…' : warnings.length ? `${warnings.length} warning${warnings.length === 1 ? '' : 's'}` : 'No warnings'}</span>
        {save.isError && <span className="type-meta text-status-failed">Couldn't save. Try again.</span>}
      </div>
      {warnings.length > 0 && (
        <ul aria-label="Warnings" className="flex flex-col gap-1 rounded-lg border border-status-waiting/30 bg-status-waiting/5 p-2">
          {warnings.map((w) => (
            <li key={w} className="flex gap-1.5 type-meta text-text-body">
              <TriangleAlert size={12} className="mt-0.5 flex-none text-status-waiting" />
              <span className="type-code">{w}</span>
            </li>
          ))}
        </ul>
      )}
      {checked?.preview && <SidebarPreview preview={checked.preview} />}
      <Layer title="Poseidon's rules" src={saved?.platform} />
      {saved?.org && <Layer title="Your organization's rules" src={saved.org} />}
    </div>
  )
}

// SidebarPreview is the sidebar the draft draws: each tab's count, then each section with its first rows.
function SidebarPreview({ preview }: { preview: SidebarResponse }) {
  return (
    <div aria-label="Preview" className="rounded-lg border border-border-hairline p-3">
      <div className="mb-2 flex flex-wrap gap-x-3 type-meta text-text-faint">
        <span className="type-label">Preview</span>
        {preview.tabs.map((t) => (
          <span key={t.id}>
            {t.title} {t.count}
          </span>
        ))}
      </div>
      {preview.sections
        .filter((s) => s.total > 0 || s.showEmpty)
        .map((s) => {
          const rows = s.groups.flatMap((g) => g.chats)
          return (
            <div key={s.id} className="mb-2">
              <div className="flex items-center gap-2 type-ui font-medium text-text-strong">
                <span className="flex-1">{s.title}</span>
                <span className="type-meta text-text-faint">{s.total}</span>
              </div>
              {rows.slice(0, 3).map((c) => (
                <p key={c.id} className="truncate pl-2 type-meta text-text-muted">
                  {c.title || c.live?.summary || c.preview || c.vessel || 'Untitled chat'}
                </p>
              ))}
              {s.takenBy && Object.keys(s.takenBy).length > 0 && (
                <p className="pl-2 type-meta text-text-faint">
                  Also matched, picked earlier by: {Object.entries(s.takenBy).map(([id, n]) => `${id} ${n}`).join(', ')}
                </p>
              )}
            </div>
          )
        })}
    </div>
  )
}

function Layer({ title, src }: { title: string; src?: string }) {
  const [open, setOpen] = useState(false)
  if (!src) return null
  return (
    <div>
      <button type="button" onClick={() => setOpen((v) => !v)} aria-expanded={open} className="flex items-center gap-1 type-ui text-text-muted hover:text-text-strong">
        <ChevronRight size={12} className={cn('transition-transform', open && 'rotate-90')} />
        {title}
      </button>
      {open && <pre className="mt-1 overflow-x-auto rounded-lg bg-surface-inset p-3 type-code text-text-body">{src}</pre>}
    </div>
  )
}
