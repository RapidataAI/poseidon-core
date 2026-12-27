import { useState, type ComponentPropsWithRef } from 'react'
import { ChevronDown, ChevronsUpDown } from 'lucide-react'
import type { Chat, Login, Session } from '@/api/types'
import { loginSwitchSlot } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { cn } from '@/lib/utils'
import { timeUntil } from '@/lib/format'

// Logins lists the main agent login(s) and collapses secondary logins behind a header toggle;
// a row whose module offers a switch opens it, unless the reader may only view the chat.
export function Logins({ chat, session, vessel, className }: { chat: Chat; session?: Session; vessel: string; className?: string }) {
  const [expandedFor, setExpandedFor] = useState<string | null>(null)
  const logins = session?.logins ?? []
  if (!session || logins.length === 0) return null
  const primary = logins.filter((l) => l.main)
  const secondary = primary.length > 0 ? logins.filter((l) => !l.main) : []
  const expanded = expandedFor === vessel
  const visible = primary.length === 0 || expanded ? logins : primary
  const switches = loginSwitchSlot()
  return (
    <div className={cn('py-1', className)} aria-label="Logins">
      <div className="mb-1 flex items-center gap-2">
        <span className="flex-none type-label text-text-faint">Logins</span>
        {session.credentialStale && <span className="min-w-0 truncate type-meta text-status-review">restart pending</span>}
        {secondary.length > 0 && (
          <button
            type="button"
            onClick={() => setExpandedFor(expanded ? null : vessel)}
            aria-expanded={expanded}
            title={secondary.map((l) => l.provider).join(', ')}
            className="ml-auto inline-flex flex-none items-center gap-0.5 rounded px-1 -mr-1 type-meta text-text-faint hover:bg-surface-hover hover:text-text-body"
          >
            {expanded ? 'Less' : `+${secondary.length} more`}
            <ChevronDown size={12} aria-hidden className={cn('transition-transform', expanded && 'rotate-180')} />
          </button>
        )}
      </div>
      <ul className="-mx-1.5 space-y-0.5">
        {visible.map((login) => {
          const Switch = chat.viewOnly ? undefined : switches.get(login.module)
          const key = `${login.module}:${login.tokenId ?? login.account}`
          const row = <LoginLine login={login} switchable={!!Switch} />
          return (
            <li key={key}>
              {Switch ? (
                <SlotBoundary moduleId={login.module} slot="LoginSwitch" resetKey={chat.id}>
                  <Switch chat={chat} session={session} vessel={vessel} login={login}>
                    {row}
                  </Switch>
                </SlotBoundary>
              ) : (
                row
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

function LoginLine({ login, switchable, ...rest }: { login: Login; switchable: boolean } & ComponentPropsWithRef<'button'>) {
  const body = (
    <>
      <span className="min-w-0 flex-1">
        <span className="flex items-center gap-1.5">
          <span className="truncate type-ui text-text-strong">{login.provider}</span>
          {login.main && (
            <span className="flex-none rounded-full bg-accent-live/12 px-1.5 type-meta leading-4 text-accent-live">main</span>
          )}
        </span>
        <span className="flex flex-wrap gap-x-1.5 type-meta text-text-muted">
          <span className="max-w-full truncate">{login.account}</span>
          {login.usage?.map((w) => (
            <span key={w.label} title={resetLabel(w.resetsAt)} className={cn('whitespace-nowrap', w.used >= 0.9 && 'text-status-failed')}>
              · {w.label} {Math.round(w.used * 100)}%
            </span>
          ))}
        </span>
      </span>
      {switchable && <ChevronsUpDown size={13} className="flex-none text-text-faint" />}
    </>
  )
  const base = 'flex w-full items-center gap-2 rounded-md px-1.5 py-1 text-left'
  if (!switchable) return <div className={base}>{body}</div>
  // The module's popover trigger (asChild) passes its handlers and ref through rest.
  return (
    <button type="button" aria-label={`Switch ${login.provider} login`} className={cn(base, 'hover:bg-surface-hover')} {...rest}>
      {body}
    </button>
  )
}

function resetLabel(resetsAt?: string): string | undefined {
  const reset = timeUntil(resetsAt)
  return reset && reset !== 'now' ? `resets in ${reset}` : undefined
}
