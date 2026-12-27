import { useState } from 'react'
import { History, Pencil, Trash2 } from 'lucide-react'
import { useMemory, useRevertMemory, useSaveMemoryFile } from './api'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import type { MemoryState } from './types'
import { Markdown } from '@/components/Markdown'
import { HistoryDialog } from '@/components/PacksPanel'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog'

type MemoryFile = MemoryState['files'][number]

// MEMORY.md is the index the agent loads every session, so it leads; the rest follow by path.
function ordered(files: MemoryFile[]): MemoryFile[] {
  return [...files].sort((a, b) => (a.path === 'MEMORY.md' ? -1 : b.path === 'MEMORY.md' ? 1 : a.path.localeCompare(b.path)))
}

const DELETING = 'memory.delete'

export function MemoryPanel() {
  const { data, error, isLoading } = useMemory()
  const save = useSaveMemoryFile()
  const revert = useRevertMemory()
  const [editing, setEditing] = useState<MemoryFile | null>(null)
  const [history, setHistory] = useState(false)
  const deleting = usePendingIds(DELETING)

  if (isLoading) return <p className="type-body text-text-muted">Loading…</p>
  if (error || !data) return <p className="type-body text-status-failed">Could not load your memory.</p>
  const files = ordered(data.files).filter((f) => !deleting.has(f.path))
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center justify-between gap-2">
        <p className="type-meta text-text-muted">
          {files.length === 0
            ? 'Nothing yet. Sessions save what they learn about you here.'
            : `${files.length} file${files.length === 1 ? '' : 's'} · r${data.rev}`}
        </p>
        <Button size="xs" variant="outline" disabled={data.rev === 0} onClick={() => setHistory(true)}>
          <History size={12} /> History
        </Button>
      </div>
      {save.error && <p className="type-meta text-status-failed">{save.error.message}</p>}
      {files.map((f) => (
        <div key={f.path} className="rounded-md border border-border-hairline bg-surface-card">
          <div className="flex items-center justify-between gap-2 border-b border-border-hairline px-3 py-1.5">
            <span className="truncate type-code text-text-muted">{f.path}</span>
            <div className="flex flex-none gap-1">
              <Button size="xs" variant="ghost" aria-label={`Edit ${f.path}`} onClick={() => setEditing(f)}>
                <Pencil size={12} />
              </Button>
              <Button
                size="xs"
                variant="ghost"
                aria-label={`Delete ${f.path}`}
                disabled={save.isPending}
                onClick={() => actLater(DELETING, [f.path], `Deleted ${f.path}`, () => save.mutateAsync({ path: f.path, body: null }))}
              >
                <Trash2 size={12} />
              </Button>
            </div>
          </div>
          <div className="min-w-0 px-3 py-2 type-body">
            <Markdown>{f.body}</Markdown>
          </div>
        </div>
      ))}
      {editing && <MemoryEditor file={editing} onClose={() => setEditing(null)} />}
      {history && (
        <HistoryDialog
          pack={data.pack}
          rev={data.rev}
          onRevert={{ mutate: (r) => revert.mutate(r), isPending: revert.isPending, error: revert.error }}
          onClose={() => setHistory(false)}
        />
      )}
    </div>
  )
}

function MemoryEditor({ file, onClose }: { file: MemoryFile; onClose: () => void }) {
  const save = useSaveMemoryFile()
  const [draft, setDraft] = useState(file.body)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-hidden sm:max-w-[820px]">
        <DialogHeader>
          <DialogTitle className="truncate type-code">{file.path}</DialogTitle>
        </DialogHeader>
        <textarea
          aria-label="Memory content"
          value={draft}
          spellCheck={false}
          onChange={(e) => setDraft(e.target.value)}
          className="scroll h-[55vh] w-full resize-none rounded-md border border-border-hairline bg-surface-inset p-3 type-code text-text-body"
        />
        {save.error && <p className="type-meta text-status-failed">{save.error.message}</p>}
        <div className="flex items-center justify-between gap-2">
          <p className="type-meta text-text-muted">Running sessions pick it up at their next sync.</p>
          <Button
            size="sm"
            disabled={save.isPending || draft === file.body}
            onClick={() => save.mutate({ path: file.path, body: draft }, { onSuccess: onClose })}
          >
            {save.isPending ? 'Saving…' : 'Save'}
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}
