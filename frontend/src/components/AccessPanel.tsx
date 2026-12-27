import { useState } from 'react'
import { ChevronRight, Search } from 'lucide-react'
import type { AccessPerson } from '@/api/types'
import { Avatar } from '@/components/Avatar'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { timeAgo } from '@/lib/format'
import { cn } from '@/lib/utils'
import { type AccessModel, displayName, type GroupModel, groupsOf, reachText, reasonText, type RoleModel, roleSummary, rolesOf, useAccessModel } from '@/components/access/model'
import { AccessLoaded, BrokenBanner, PermissionList, ReadOnlyNote, RoleBadge, SourceChip } from '@/components/access/parts'

type Tab = 'people' | 'groups' | 'roles'
const FACES = 5
const ALL_ROLES = '*'

// AccessPanel shows who holds which role and why, the identity groups behind them, and what each role grants.
// Roles and bindings are reviewed in git, so nothing here edits.
export function AccessPanel() {
  const state = useAccessModel()
  return <AccessLoaded state={state}>{state.model && <Directory model={state.model} />}</AccessLoaded>
}

function Directory({ model }: { model: AccessModel }) {
  const [tab, setTab] = useState<Tab>('people')
  const groups = groupsOf(model)
  const tabs: [Tab, string, number][] = [
    ['people', 'People', model.people.length],
    ['groups', 'Groups', groups.length],
    ['roles', 'Roles', model.roles.length],
  ]
  return (
    <div className="flex flex-col gap-4">
      <ReadOnlyNote />
      <BrokenBanner model={model} />
      <div role="tablist" aria-label="Access" className="flex gap-1 border-b border-border-hairline">
        {tabs.map(([id, label, n]) => (
          <button
            key={id}
            type="button"
            role="tab"
            aria-selected={tab === id}
            onClick={() => setTab(id)}
            className={cn(
              '-mb-px flex items-center gap-1.5 border-b-2 px-3 py-2 type-ui',
              tab === id ? 'border-primary font-medium text-text-strong' : 'border-transparent text-text-muted hover:text-text-strong',
            )}
          >
            {label}
            <span className="rounded bg-surface-inset px-1.5 type-meta text-text-muted">{n}</span>
          </button>
        ))}
      </div>
      {tab === 'people' && <PeopleTab model={model} />}
      {tab === 'groups' && <GroupsTab groups={groups} />}
      {tab === 'roles' && <RolesTab model={model} />}
    </div>
  )
}

function PeopleTab({ model }: { model: AccessModel }) {
  const [query, setQuery] = useState('')
  const [role, setRole] = useState('')
  const q = query.trim().toLowerCase()
  const shown = model.people.filter(
    (p) => (!role || p.roles.some((g) => g.role === role)) && (!q || p.email.includes(q) || p.groups.some((g) => g.includes(q))),
  )
  return (
    <div className="flex flex-col gap-3">
      <div className="flex gap-2">
        <div className="relative min-w-0 flex-1">
          <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-text-faint" />
          <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search" aria-label="Search people" className="pl-9" />
        </div>
        <Select value={role || ALL_ROLES} onValueChange={(to) => setRole(to === ALL_ROLES ? '' : to)}>
          <SelectTrigger aria-label="Filter by role" className="w-36 flex-none">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL_ROLES}>All roles</SelectItem>
            {model.roles
              .filter((r) => r.holders.length)
              .map((r) => (
                <SelectItem key={r.role.name} value={r.role.name}>
                  {r.role.name} ({r.holders.length})
                </SelectItem>
              ))}
          </SelectContent>
        </Select>
      </div>
      <div className="rounded-lg border border-border-hairline">
        <div className="hidden grid-cols-[minmax(0,1fr)_7rem_minmax(0,1fr)_5.5rem] gap-3 border-b border-border-hairline bg-surface-inset/60 px-3 py-2 type-label text-text-muted md:grid">
          <span>Person</span>
          <span>Role</span>
          <span>Assigned via</span>
        </div>
        <ul className="divide-y divide-border-hairline">
          {shown.length === 0 && <li className="p-4 type-body text-text-muted">Nobody matches.</li>}
          {shown.map((p) => (
            <PersonRow key={p.email} person={p} />
          ))}
        </ul>
      </div>
    </div>
  )
}

function PersonRow({ person }: { person: AccessPerson }) {
  const roles = rolesOf(person)
  const isAdmin = roles.some((r) => r.role === 'admin')
  const shown = roles.filter((r) => !isAdmin || r.role === 'admin' || !['member', 'viewer'].includes(r.role))
  return (
    <li className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-x-3 gap-y-1.5 px-3 py-2.5 md:grid-cols-[minmax(0,1fr)_5.5rem_minmax(0,11rem)] md:items-center">
      <span className="flex min-w-0 items-center gap-2.5">
        <Avatar email={person.email} name={displayName(person.email)} sizePx={26} />
        <span className="flex min-w-0 flex-col">
          <span className="truncate type-ui font-medium text-text-strong">{displayName(person.email)}</span>
          <span className="truncate type-meta text-text-muted" title={person.groupsAt ? `Groups synced ${timeAgo(person.groupsAt)} ago` : undefined}>
            {person.email}
          </span>
        </span>
      </span>
      <span className="flex flex-wrap justify-end gap-1 md:justify-start">
        {shown.map((r) => (
          <RoleBadge key={r.role} role={r.role} />
        ))}
        {shown.length === 0 && <span className="type-meta text-text-muted">No role</span>}
      </span>
      <span className="col-span-2 flex flex-wrap gap-1 pl-[2.25rem] md:col-span-1 md:pl-0">
        {shown.flatMap((r) =>
          r.why.map((g) => <SourceChip key={`${r.role} ${g.source} ${g.via}`} grant={g} />),
        )}
        {!person.groupsAt && <span className="type-meta text-status-waiting">groups never synced</span>}
      </span>
    </li>
  )
}

function GroupsTab({ groups }: { groups: GroupModel[] }) {
  const [open, setOpen] = useState<string | null>(null)
  return (
    <div className="flex flex-col gap-2">
      <p className="type-meta text-text-muted">Groups come from your identity provider; a binding in git gives each one a role.</p>
      <ul className="divide-y divide-border-hairline rounded-lg border border-border-hairline">
        {groups.map((g) => {
          const broken = g.roles.find((r) => !r.binding.ready)
          return (
            <li key={g.name}>
              <button
                type="button"
                aria-expanded={open === g.name}
                onClick={() => setOpen(open === g.name ? null : g.name)}
                className="flex w-full items-center gap-3 px-3 py-2.5 text-left hover:bg-surface-hover"
              >
                <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <span className="truncate type-ui font-medium text-text-strong">{g.name}</span>
                  <span className={cn('type-meta', broken ? 'text-status-failed' : 'text-text-muted')}>
                    {broken ? `Gives nothing: ${reasonText(broken.binding.reason)}` : `${g.members.length} ${g.members.length === 1 ? 'person' : 'people'}`}
                  </span>
                </span>
                <span className="hidden sm:flex">
                  <Faces people={g.members} />
                </span>
                <span className="flex flex-none items-center gap-1">
                  {g.roles.map((r) => (
                    <RoleBadge key={r.role} role={r.role} muted={!r.binding.ready} />
                  ))}
                </span>
                <ChevronRight className={cn('size-4 flex-none text-text-faint transition-transform', open === g.name && 'rotate-90')} />
              </button>
              {open === g.name && (
                <ul className="flex flex-col gap-1 border-t border-border-hairline bg-surface-inset/40 px-3 py-2">
                  {g.members.length === 0 && <li className="type-ui text-text-muted">Nobody signed in is synced into it.</li>}
                  {g.members.map((p) => (
                    <li key={p.email} className="flex items-center gap-2">
                      <Avatar email={p.email} name={displayName(p.email)} sizePx={20} />
                      <span className="min-w-0 truncate type-ui text-text-body">{p.email}</span>
                    </li>
                  ))}
                </ul>
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

function Faces({ people }: { people: AccessPerson[] }) {
  return (
    <span className="flex items-center">
      {people.slice(0, FACES).map((p) => (
        <Avatar key={p.email} email={p.email} name={displayName(p.email)} sizePx={20} className="-mr-1 ring-2 ring-surface-app" />
      ))}
      {people.length > FACES && <span className="ml-2 type-meta text-text-muted">+{people.length - FACES}</span>}
    </span>
  )
}

function RolesTab({ model }: { model: AccessModel }) {
  const [open, setOpen] = useState<string | null>(null)
  return (
    <ul className="divide-y divide-border-hairline rounded-lg border border-border-hairline">
      {model.roles.map((r) => (
        <li key={r.role.name}>
          <button
            type="button"
            aria-expanded={open === r.role.name}
            onClick={() => setOpen(open === r.role.name ? null : r.role.name)}
            className="flex w-full items-center gap-3 px-3 py-2.5 text-left hover:bg-surface-hover"
          >
            <RoleBadge role={r.role.name} />
            <span className="type-meta text-text-faint">{r.role.builtin ? 'built in' : 'from git'}</span>
            <span className={cn('min-w-0 flex-1 truncate type-ui', r.role.ready ? 'text-text-body' : 'text-status-failed')}>{roleSummary(r, model)}</span>
            <span className="flex-none type-meta text-text-muted">
              {r.holders.length} {r.holders.length === 1 ? 'person' : 'people'}
            </span>
            <ChevronRight className={cn('size-4 flex-none text-text-faint transition-transform', open === r.role.name && 'rotate-90')} />
          </button>
          {open === r.role.name && <RoleDetail r={r} model={model} />}
        </li>
      ))}
    </ul>
  )
}

function RoleDetail({ r, model }: { r: RoleModel; model: AccessModel }) {
  if (!r.role.ready)
    return (
      <div className="flex flex-col gap-1 border-t border-border-hairline bg-surface-inset/40 px-3 py-3">
        <p className="type-ui text-status-failed">{reasonText(r.role.reason)}</p>
        <p className="type-meta text-text-muted">As written in git:</p>
        {r.role.rules.map((rule, i) => (
          <p key={i} className="type-code break-words text-text-muted">
            {rule.permissions.join(', ')}
            {rule.resources?.length ? ` on ${rule.resources.join(', ')}` : ''}
          </p>
        ))}
      </div>
    )
  return (
    <div className="border-t border-border-hairline bg-surface-inset/40 px-3 py-3">
      <PermissionList
        modules={model.modules}
        showOff={r.role.name !== 'admin' && r.role.builtin}
        mark={(p) => {
          const reach = r.grants.get(p.permission)
          return { on: !!reach, note: reachText(reach) || undefined }
        }}
      />
    </div>
  )
}
