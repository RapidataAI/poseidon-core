import type { ReactNode } from 'react'
import { AlertTriangle, Check, KeyRound, Minus, User, Users } from 'lucide-react'
import { ApiError } from '@/api/client'
import type { AccessPermission } from '@/api/types'
import { cn } from '@/lib/utils'
import { type AccessModel, BUILTIN_ORDER, type Grant, type ModuleGroup, reasonText, sourceLabel, splitOpenOnly } from './model'

export function RoleBadge({ role, muted, className }: { role: string; muted?: boolean; className?: string }) {
  return (
    <span
      className={cn(
        'inline-flex flex-none items-center rounded px-1.5 py-px type-meta font-medium',
        muted
          ? 'bg-surface-inset text-text-muted'
          : role === 'admin'
            ? 'bg-primary/10 text-primary'
            : BUILTIN_ORDER.includes(role)
              ? 'bg-surface-inset text-text-strong'
              : 'bg-status-waiting/10 text-text-strong',
        className,
      )}
    >
      {role}
    </span>
  )
}

export function AccessLoaded({ state, children }: { state: { isLoading: boolean; error: Error | null }; children: ReactNode }) {
  if (state.isLoading) return <p className="type-body text-text-muted">Loading access…</p>
  if (state.error) {
    const status = state.error instanceof ApiError ? state.error.status : 0
    return (
      <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">
        {status === 404 ? 'Access is not available on this gateway.' : 'Could not load access.'}
      </p>
    )
  }
  return <>{children}</>
}

export function ReadOnlyNote() {
  return <p className="type-meta text-text-muted">Read-only: roles and bindings live in git; change them through a pull request.</p>
}

export function SourceChip({ grant, className }: { grant: Grant; className?: string }) {
  const Icon = grant.source === 'binding' ? (grant.via === 'user binding' ? User : Users) : KeyRound
  return (
    <span className={cn('inline-flex max-w-full items-center gap-1 rounded border border-border-hairline px-1.5 py-px type-meta text-text-muted', className)}>
      <Icon className="size-3 flex-none" />
      <span className="truncate">{sourceLabel(grant)}</span>
    </span>
  )
}

interface PermissionMark {
  on: boolean
  note?: ReactNode
}

// PermissionList shows permissions by module with their titles; modules that only open fold into one line.
export function PermissionList({ modules, mark, showOff = true }: { modules: ModuleGroup[]; mark: (p: AccessPermission) => PermissionMark; showOff?: boolean }) {
  const { full, openOnly } = splitOpenOnly(modules)
  const opens = openOnly.map((m) => ({ m, ...mark(m.permissions[0]) })).filter((x) => showOff || x.on)
  return (
    <div className="flex flex-col gap-3">
      {full.map((m) => {
        const rows = m.permissions.map((p) => ({ p, ...mark(p) })).filter((x) => showOff || x.on)
        if (!rows.length) return null
        return (
          <div key={m.id} className="flex flex-col gap-1">
            <span className="type-label text-text-muted">{m.title}</span>
            {rows.map(({ p, on, note }) => (
              <div key={p.permission} className="flex items-baseline justify-between gap-3" title={p.permission}>
                <span className={cn('flex min-w-0 items-baseline gap-1.5 type-ui', on ? 'text-text-body' : 'text-text-faint')}>
                  {on ? <Check className="size-3.5 flex-none translate-y-0.5 text-status-done" /> : <Minus className="size-3.5 flex-none translate-y-0.5" />}
                  {p.title}
                </span>
                {note && <span className="flex-none text-right type-meta text-text-muted">{note}</span>}
              </div>
            ))}
          </div>
        )
      })}
      {opens.length > 0 && (
        <div className="flex flex-col gap-1.5">
          <span className="type-label text-text-muted">Open a module</span>
          <div className="flex flex-wrap gap-1">
            {opens.map(({ m, on, note }) => (
              <span
                key={m.id}
                title={m.permissions[0].permission}
                className={cn('rounded px-1.5 py-px type-meta', on ? 'bg-surface-inset text-text-body' : 'text-text-faint line-through')}
              >
                {m.title}
                {on && note ? <span className="text-text-muted"> · {note}</span> : null}
              </span>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

export function BrokenBanner({ model }: { model: AccessModel }) {
  const roles = model.roles.filter((r) => !r.role.ready)
  const bindings = model.roles.flatMap((r) => r.bindings).filter((b) => !b.ready)
  if (!roles.length && !bindings.length) return null
  return (
    <div className="flex items-start gap-2 rounded-lg border border-status-failed/30 bg-status-failed/5 px-3 py-2 type-ui text-text-body">
      <AlertTriangle className="mt-0.5 size-4 flex-none text-status-failed" />
      <ul className="flex min-w-0 flex-col gap-0.5">
        {roles.map((r) => (
          <li key={r.role.name}>
            Role <span className="font-medium">{r.role.name}</span> grants nothing: {reasonText(r.role.reason)}.
          </li>
        ))}
        {bindings.map((b) => (
          <li key={b.name}>
            Binding <span className="font-medium">{b.name}</span> applies nothing: {reasonText(b.reason)}.
          </li>
        ))}
      </ul>
    </div>
  )
}
