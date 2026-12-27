import { useState } from 'react'
import type { ShareRole, UserSummary } from '@/api/types'
import { Avatar } from '@/components/Avatar'
import { Button } from '@/components/ui/button'
import { useMediaQuery } from '@/lib/useMediaQuery'
import { cn } from '@/lib/utils'
import { displayName, type ChatPeople } from '../chatRowActions'
import { RoleMenu } from './RoleMenu'
import { PHONE } from './session'

const MAX_MATCHES = 5

function matchesQuery(u: UserSummary, q: string) {
  return u.email.toLowerCase().includes(q) || (u.name ?? '').toLowerCase().includes(q)
}

// AddPeople is the invite field: a person, the role they get, Invite. The role starts at Can view: edit access
// reaches the session's terminal, so it is always picked on purpose.
export function AddPeople({ people, prompts }: { people: ChatPeople; prompts: boolean }) {
  const phone = useMediaQuery(PHONE)
  const [query, setQuery] = useState('')
  const [role, setRole] = useState<ShareRole>('viewer')
  const [active, setActive] = useState(0)

  const listed = new Map<string, UserSummary>()
  for (const s of people.shares) if (people.pendingOf(s) !== 'remove') listed.set(s.id, s)
  if (people.hostOwner) listed.set(people.hostOwner.id, people.hostOwner)
  if (people.me) listed.set(people.me.id, people.me)

  const q = query.trim().toLowerCase()
  const matches = q ? people.users.filter((u) => !listed.has(u.id) && matchesQuery(u, q)).slice(0, MAX_MATCHES) : []
  const already = q && matches.length === 0 ? [...listed.values()].find((u) => matchesQuery(u, q)) : undefined
  const target = matches[Math.min(active, matches.length - 1)]

  const invite = (u: UserSummary | undefined) => {
    if (!u) return
    people.add(u, role)
    setQuery('')
    setActive(0)
  }

  return (
    <div>
      <div className="flex items-center gap-2">
        <div className="flex min-w-0 flex-1 items-center rounded-lg border border-border-hairline bg-surface-card pr-1 focus-within:border-border-strong focus-within:ring-2 focus-within:ring-ring/30">
          <input
            value={query}
            onChange={(e) => {
              setQuery(e.target.value)
              setActive(0)
            }}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault()
                invite(target)
              } else if (e.key === 'ArrowDown' && matches.length) {
                e.preventDefault()
                setActive((i) => (i + 1) % matches.length)
              } else if (e.key === 'ArrowUp' && matches.length) {
                e.preventDefault()
                setActive((i) => (i - 1 + matches.length) % matches.length)
              }
            }}
            role="combobox"
            aria-expanded={!!q}
            aria-controls="share-matches"
            aria-label="Add people"
            data-share-field
            placeholder={phone ? 'Name or email' : 'Add people by name or email'}
            className="h-9 min-w-0 flex-1 bg-transparent px-3 type-body text-text-body placeholder:text-text-faint focus:outline-none"
          />
          <RoleMenu role={role} prompts={prompts} label="Role for people you invite" onRole={setRole} />
        </div>
        <Button size="sm" variant={target ? 'default' : 'outline'} className="h-9" disabled={!target} onClick={() => invite(target)}>
          Invite
        </Button>
      </div>
      {q && (
        <ul id="share-matches" role="listbox" aria-label="Matching people" className="mt-1.5 overflow-hidden rounded-lg border border-border-hairline bg-surface-card py-1">
          {matches.length === 0 ? (
            <li className="px-3 py-2 type-meta text-text-muted">
              {already ? `${displayName(already)} already has access` : `No one in your organization matches “${query.trim()}”`}
            </li>
          ) : (
            matches.map((u) => (
              <li key={u.id} role="option" aria-selected={u === target}>
                <button
                  type="button"
                  onClick={() => invite(u)}
                  onMouseEnter={() => setActive(matches.indexOf(u))}
                  className={cn('flex w-full items-center gap-2.5 px-3 py-1.5 text-left', u === target && 'bg-surface-hover')}
                >
                  <Avatar name={u.name} email={u.email} sizePx={24} />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate type-ui text-text-strong">{displayName(u)}</span>
                    {u.name && <span className="block truncate type-meta text-text-muted">{u.email}</span>}
                  </span>
                  {u === target && <span className="flex-none type-meta text-text-faint">Enter</span>}
                </button>
              </li>
            ))
          )}
        </ul>
      )}
    </div>
  )
}
