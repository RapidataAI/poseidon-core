import { useState } from 'react'
import type { PackChanges } from '@/api/types'
import { hunks, lineDiff } from '@/lib/lineDiff'

export function FileDiff({ file }: { file: PackChanges['files'][number] }) {
  const [full, setFull] = useState(false)
  const diff = file.binary ? null : lineDiff(file.before ?? '', file.after ?? '')
  const shown = diff && (full ? [{ oldStart: 1, newStart: 1, lines: diff }] : hunks(diff))
  const adds = diff?.filter((l) => l.kind === 'add').length ?? 0
  const dels = diff?.filter((l) => l.kind === 'del').length ?? 0
  const badge = { added: 'text-status-done', removed: 'text-status-failed', modified: 'text-amber-600 dark:text-amber-300' }[file.status]
  return (
    <div className="overflow-hidden rounded-md border border-border-hairline">
      <div className="flex items-center gap-2 border-b border-border-hairline bg-surface-inset px-3 py-1.5">
        <span className={`type-meta font-medium ${badge}`}>{file.status}</span>
        <span className="min-w-0 flex-1 truncate type-code text-text-body">{file.path}</span>
        {diff && (
          <span className="type-meta">
            <span className="text-status-done">+{adds}</span> <span className="text-status-failed">−{dels}</span>
          </span>
        )}
        {diff && file.status === 'modified' && (
          <button type="button" className="type-meta text-primary hover:underline" onClick={() => setFull(!full)}>
            {full ? 'changes only' : 'full file'}
          </button>
        )}
      </div>
      {file.binary ? (
        <p className="p-3 type-meta text-text-muted">Binary file.</p>
      ) : !shown ? (
        <p className="p-3 type-meta text-text-muted">Too large to diff here.</p>
      ) : (
        <table className="w-full border-collapse font-mono text-[length:calc(11px*var(--code-zoom,1))] leading-[calc(20px*var(--code-zoom,1))]">
          <tbody>
            {shown.map((h, hi) => (
              <HunkRows key={hi} hunk={h} first={hi === 0} />
            ))}
          </tbody>
        </table>
      )}
    </div>
  )
}

export function HunkRows({ hunk, first }: { hunk: ReturnType<typeof hunks>[number]; first: boolean }) {
  const tone = { same: '', add: 'bg-green-500/10', del: 'bg-red-500/10' }
  const sign = { same: ' ', add: '+', del: '−' }
  return (
    <>
      {!first && (
        <tr>
          <td colSpan={3} className="bg-surface-inset px-3 text-text-faint">
            @@ −{hunk.oldStart} +{hunk.newStart} @@
          </td>
        </tr>
      )}
      {hunk.lines.map((l, i) => (
        <tr key={i} className={tone[l.kind]}>
          <td className="w-10 select-none pr-2 text-right text-text-faint">{l.oldNo ?? ''}</td>
          <td className="w-10 select-none pr-2 text-right text-text-faint">{l.newNo ?? ''}</td>
          <td className="whitespace-pre-wrap break-all pr-3 text-text-body">
            <span className="select-none text-text-faint">{sign[l.kind]} </span>
            {l.text}
          </td>
        </tr>
      ))}
    </>
  )
}
