import { useState } from 'react'
import { Construction, TriangleAlert } from 'lucide-react'
import { ApiError } from '@/api/client'
import { useMaintenance, useSetMaintenance } from '@/api/hooks'
import type { Maintenance } from '@/api/types'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'

const when = (iso: string) =>
  new Date(iso).toLocaleString(undefined, { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' })

// MaintenancePage replaces the whole dashboard for everyone but admins while maintenance is on.
export function MaintenancePage({ state }: { state: Maintenance }) {
  return (
    <main className="flex min-h-dvh items-center justify-center bg-surface-app p-4 text-text-body">
      <div className="flex w-full max-w-md flex-col items-center gap-3 rounded-xl border border-border-hairline bg-surface-panel p-6 text-center">
        <Construction size={28} className="text-status-waiting" />
        <h1 className="type-title text-text-strong">Poseidon is in maintenance</h1>
        <p className="type-body">{state.notice}</p>
        <p className="type-meta text-text-muted">Your chats are safe. This page reloads by itself once Poseidon is back.</p>
      </div>
    </main>
  )
}

// MaintenanceBanner reminds an admin, on every page, that what they do now may not survive the move.
export function MaintenanceBanner({ state }: { state: Maintenance }) {
  return (
    <div className="pointer-events-none fixed inset-x-2 bottom-2 z-50 flex justify-center">
      <div
        role="status"
        className="pointer-events-auto flex max-w-full items-center gap-2 rounded-xl border border-status-waiting bg-surface-panel px-3 py-1.5 text-text-body shadow-2xl"
      >
        <TriangleAlert size={14} className="flex-none text-status-waiting" />
        <span className="min-w-0 type-ui">
          <span className="font-semibold text-text-strong">Maintenance:</span> Poseidon is moving. Changes after {when(state.changedAt)} may be
          lost.
        </span>
      </div>
    </div>
  )
}

// MaintenancePanel is Settings › Admin › Maintenance: the switch, its message and when it should end.
export function MaintenancePanel() {
  const { data: state, isLoading, error } = useMaintenance()
  if (isLoading) return <p className="type-body text-text-muted">Loading maintenance…</p>
  if (error || !state) return <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">Could not load maintenance.</p>
  if (!state.admin) return <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">Only an admin can switch maintenance.</p>
  return <MaintenanceForm key={`${state.on}-${state.changedAt}`} state={state} />
}

function MaintenanceForm({ state }: { state: Maintenance }) {
  const save = useSetMaintenance()
  const [message, setMessage] = useState(state.message)
  const [endsAt, setEndsAt] = useState(state.endsAt ? toLocalInput(new Date(state.endsAt)) : '')
  const submit = (on: boolean) =>
    save.mutate({ on, message, endsAt: endsAt ? new Date(endsAt).toISOString() : null })
  const err = save.error instanceof ApiError ? save.error.message : save.error ? 'Could not switch maintenance.' : null

  return (
    <div className="flex flex-col gap-4">
      <p className="type-body">
        {state.on ? (
          <>
            <span className="font-semibold text-status-waiting">On</span> since {when(state.changedAt)}
            {state.changedBy && `, turned on by ${state.changedBy}`}. Only admins can use Poseidon.
          </>
        ) : (
          <>
            <span className="font-semibold text-text-strong">Off.</span> Turning it on interrupts every running turn of other people's sessions
            and refuses everything else they send it, from the dashboard, chat bots, webhooks or the API, with the message below.
          </>
        )}
      </p>
      <label className="flex flex-col gap-1.5">
        <span className="type-label text-text-muted">Message</span>
        <Textarea
          value={message}
          onChange={(e) => setMessage(e.target.value)}
          placeholder="Poseidon is down for scheduled maintenance."
          className="min-h-16"
        />
      </label>
      <label className="flex flex-col gap-1.5">
        <span className="type-label text-text-muted">Expected back by (optional)</span>
        <Input type="datetime-local" value={endsAt} onChange={(e) => setEndsAt(e.target.value)} className="w-fit" />
      </label>
      {err && <p className="type-meta text-status-failed">{err}</p>}
      <div className="flex flex-wrap gap-2">
        {state.on ? (
          <>
            <Button onClick={() => submit(true)} disabled={save.isPending}>
              Save
            </Button>
            <Button variant="outline" onClick={() => submit(false)} disabled={save.isPending}>
              Turn off
            </Button>
          </>
        ) : (
          <Button onClick={() => submit(true)} disabled={save.isPending}>
            Turn on maintenance
          </Button>
        )}
      </div>
    </div>
  )
}

function toLocalInput(d: Date): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`
}
