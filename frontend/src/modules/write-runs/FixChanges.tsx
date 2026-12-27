import { cn } from '@/lib/utils'
import { changesOf } from './runs'
import type { AgentRun, ReplacedRun } from './types'

// FixChanges places a corrected run against the one it replaces: why that one ended, and what is different now.
export function FixChanges({ run, was }: { run: AgentRun; was: ReplacedRun }) {
  if (run.script === undefined) return null
  const changes = changesOf(run, was)
  return (
    <div className="mt-3 flex flex-col gap-1 type-ui text-text-body" data-testid="fix-changes">
      {was.status === 'failed' && (
        <div>
          <div className="type-meta font-medium text-status-failed">
            Run #{was.id} failed{was.exitCode === undefined ? '' : `, exit ${was.exitCode}`}
          </div>
          {was.output && <pre className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-lg border border-border-hairline bg-surface-inset px-3 py-2 type-code text-text-strong">{was.output.trimEnd()}</pre>}
        </div>
      )}
      {changes.length === 0 ? (
        <span className="font-medium text-text-strong">{was.approvedByYou ? `Same script, access and description as run #${was.id}, which you approved` : `Same script, access and description as run #${was.id}, which you did not approve`}</span>
      ) : (
        <>
          <span className="text-text-muted">{was.approvedByYou ? `Different from run #${was.id}, which you approved:` : `Different from run #${was.id}, which you did not approve:`}</span>
          {changes.map((c) => (
            <span key={c.text} className={cn('break-words font-medium', c.wider ? 'text-status-waiting' : 'text-text-strong')}>
              {c.text}
              {c.was !== undefined && <span className="font-normal text-text-muted"> · was: {c.was}</span>}
            </span>
          ))}
        </>
      )}
    </div>
  )
}
