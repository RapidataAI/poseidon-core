import { useState } from 'react'
import { MemoryStick, X } from 'lucide-react'
import type { Session } from '@/api/types'
import { useMachines, useSetMachine } from '@/api/hooks'
import { HIGHMEM_MACHINE, oomSinceStart, sessionMachine, switchTargets } from '@/lib/machines'
import { useChatColumn } from '@/lib/chatWidth'
import { ls } from '@/lib/storage'
import { cn } from '@/lib/utils'
import { RestartPrompt } from './RestartPrompt'
import { useRestartGuard } from './restartGuard'
import { word } from '@/lib/wording'

// OOMBanner tells the reader this session's pod was killed for memory. A
// standard session gets a one-click move to the high-memory machine.
export function OOMBanner({ session }: { session?: Session }) {
  const machines = useMachines().data
  const setMachine = useSetMachine()
  const dismissKey = session ? `oomDismissed.${session.name}` : ''
  const [dismissed, setDismissed] = useState(() => (dismissKey ? ls.get(dismissKey) : null))
  const guard = useRestartGuard(session?.name, session)
  const column = useChatColumn()
  if (!session || !oomSinceStart(session) || dismissed === session.lastOOMKill) return null

  const highmem = switchTargets(machines, sessionMachine(session)).find((m) => m.name === HIGHMEM_MACHINE)
  const dismiss = () => {
    ls.set(dismissKey, session.lastOOMKill ?? '')
    setDismissed(session.lastOOMKill ?? null)
  }
  const restartHighmem = () => {
    if (setMachine.isPending || !highmem) return
    guard.request({
      action: `Restart as ${highmem.label}`,
      done: `Restarted as ${highmem.label}`,
      detail: 'Running processes stop; files under /data and every conversation survive.',
      run: () => setMachine.mutate({ name: session.name, machine: HIGHMEM_MACHINE }),
    })
  }

  return (
    <div className="flex-none px-4 md:px-5">
      <div
        role="status"
        className={cn('mx-auto flex items-center gap-3 rounded-lg border border-status-failed/40 bg-surface-hover px-3.5 py-2.5 type-ui text-text-body', column)}
      >
        <MemoryStick size={16} className="flex-none text-status-failed" />
        <div className="min-w-0 flex-1">
          <span className="font-medium text-text-strong">{word('oom.title')}</span>{' '}
          {highmem
            ? 'The session reached its own limit, or the machine it shares with others was full. If this keeps happening, restart on a bigger machine.'
            : 'The session reached its own limit, or the machine it shares with others was full.'}
        </div>
        {highmem && (
          <button
            onClick={restartHighmem}
            disabled={setMachine.isPending}
            className="flex-none rounded-md border border-border-hairline bg-surface-card px-2.5 py-1 type-ui font-medium text-text-body hover:border-border-strong hover:text-text-strong disabled:opacity-60"
          >
            {setMachine.isPending ? 'Restarting…' : `Restart as ${highmem.label}`}
          </button>
        )}
        <button onClick={dismiss} aria-label="Dismiss" className="flex-none rounded-md p-1 text-text-muted hover:text-text-strong">
          <X size={14} />
        </button>
      </div>
      <RestartPrompt guard={guard} className={cn('mx-auto mt-2', column)} />
    </div>
  )
}
