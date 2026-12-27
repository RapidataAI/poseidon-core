import { useState } from 'react'
import { ApiError } from '@/api/client'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { useAddDelegation, useConnections, useDelegations, useRemoveDelegation } from './api'

const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

// DelegatesPanel lists the teammates whose sessions may propose writes to one of the viewer's
// sign-in servers. A proposal still waits for the viewer's approval; removing a teammate rejects theirs.
export function DelegatesPanel() {
  const { data: rows, error, isLoading } = useDelegations()
  const { data: connections } = useConnections()
  const add = useAddDelegation()
  const remove = useRemoveDelegation()
  const [proposer, setProposer] = useState('')
  const [server, setServer] = useState('')

  if (isLoading) return <p className="type-body text-text-muted">Loading…</p>
  if (error || !rows) {
    return <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">Could not load who can propose changes.</p>
  }
  const servers = (connections ?? []).filter((c) => c.auth === 'oauth')
  const title = (id: string) => servers.find((c) => c.id === id)?.title ?? id
  const chosen = server || servers[0]?.id || ''
  const valid = EMAIL.test(proposer.trim()) && chosen !== ''
  const addError = add.error instanceof ApiError ? add.error.message : add.error ? 'Saving failed. Please try again.' : null
  const removeError = remove.error ? 'Removing failed. Please try again.' : null

  return (
    <div className="flex flex-col gap-4">
      <div className="divide-y divide-border-hairline rounded-lg border border-border-hairline">
        {rows.length === 0 && <p className="p-4 type-body text-text-muted">Nobody can propose changes to your accounts.</p>}
        {rows.map((d) => (
          <div key={`${d.proposer}|${d.serverId}`} className="flex flex-wrap items-center gap-3 p-3">
            <p className="min-w-0 flex-1 truncate type-ui text-text-strong">
              {d.proposer}
              <span className="ml-2 type-meta text-text-muted">→ {title(d.serverId)}</span>
            </p>
            <Button size="xs" variant="ghost" disabled={remove.isPending} onClick={() => remove.mutate(d)}>
              Remove
            </Button>
          </div>
        ))}
        {removeError && <p className="p-3 type-meta text-status-failed">{removeError}</p>}
      </div>

      <div className="flex flex-col gap-2 rounded-lg border border-border-hairline p-3">
        <p className="type-heading text-text-strong">Let a teammate propose changes</p>
        <div className="flex flex-col gap-2 sm:flex-row">
          <Input
            aria-label="Teammate's email"
            placeholder="teammate@example.com"
            className="sm:flex-1"
            value={proposer}
            onChange={(e) => setProposer(e.target.value)}
          />
          <Select value={chosen} onValueChange={setServer} disabled={servers.length === 0}>
            <SelectTrigger aria-label="Server" className="sm:w-48">
              <SelectValue placeholder="No sign-in servers" />
            </SelectTrigger>
            <SelectContent>
              {servers.map((c) => (
                <SelectItem key={c.id} value={c.id}>
                  {c.title}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Button
            size="sm"
            disabled={!valid || add.isPending}
            onClick={() => add.mutate({ proposer: proposer.trim(), serverId: chosen }, { onSuccess: () => setProposer('') })}
          >
            Allow
          </Button>
        </div>
        {addError && <p className="type-meta text-status-failed">{addError}</p>}
      </div>
    </div>
  )
}
