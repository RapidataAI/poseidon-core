import { Fragment, useState } from 'react'
import { Lock, Pencil, Plus, Trash2 } from 'lucide-react'
import { useSearchParams } from 'react-router-dom'
import { ApiError } from '@/api/client'
import type { SecretTarget } from '@/api/types'
import { NewSecretForm } from '@/components/NewSecretForm'
import { SecretInput } from '@/components/SecretInput'
import { Button } from '@/components/ui/button'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import { type RunState, type SecretRow, errorText, runStateOf, useLayerSecrets, useSecretSlot } from '@/lib/secretRows'
import { cn } from '@/lib/utils'

const CLEARING = 'secret'
const clearId = (layer: string, name: string, target: SecretTarget) => `${layer}/${name}/${target}`

// SecretsPanel is one layer's secrets ("user", "org"), a column per slot: what sessions get and what
// approved write runs get. Values are write-only; ?secret=NAME opens the new-secret form on that name.
export function SecretsPanel({ layer }: { layer: string }) {
  const [params] = useSearchParams()
  const prefill = params.get('secret') ?? ''
  return <SecretsTable key={prefill} layer={layer} prefill={prefill} />
}

function SecretsTable({ layer, prefill }: { layer: string; prefill: string }) {
  const s = useLayerSecrets(layer)
  const slot = useSecretSlot(layer)
  const clearing = usePendingIds(CLEARING)
  const [adding, setAdding] = useState(prefill !== '')
  const [editing, setEditing] = useState<{ name: string; target: SecretTarget } | null>(null)
  const [error, setError] = useState<string | null>(null)

  if (s.isLoading) return <p className="type-body text-text-muted">Loading secrets…</p>
  if (s.error) {
    const status = s.error instanceof ApiError ? s.error.status : 0
    return (
      <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">
        {status === 404 ? 'Secrets are not available on this gateway.' : 'Could not load secrets.'}
      </p>
    )
  }

  const rows = s.rows
    .map((r) => ({
      ...r,
      session: clearing.has(clearId(layer, r.name, 'session')) ? undefined : r.session,
      run: clearing.has(clearId(layer, r.name, 'run')) ? undefined : r.run,
    }))
    .filter((r) => r.session || r.run)
  const edit = (name: string, target: SecretTarget) => {
    setAdding(false)
    setEditing({ name, target })
  }
  const save = (name: string, target: SecretTarget, value: string) => {
    setError(null)
    setEditing(null)
    slot.save(name, target, value).catch((e) => setError(errorText(e)))
  }
  const clear = (row: SecretRow, targets: SecretTarget[], label: string) =>
    actLater(
      CLEARING,
      targets.map((t) => clearId(layer, row.name, t)),
      label,
      () => Promise.all(targets.map((t) => slot.clear(row.name, t))).catch((e) => setError(errorText(e))),
    )

  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center gap-3">
        <div className="min-w-0 flex-1">
          <p className="type-heading text-text-strong">
            Secrets on {s.layerLabel} <span className="type-meta font-normal text-text-muted">{rows.length}</span>
          </p>
          <p className="type-meta text-text-muted">Env vars every session gets. Approved write runs get the same, unless a secret has its own write-run value.</p>
        </div>
        {s.canWrite && (
          <Button
            size="sm"
            onClick={() => {
              setEditing(null)
              setAdding(true)
            }}
          >
            <Plus /> New secret
          </Button>
        )}
      </div>
      {error && <p className="type-meta text-status-failed">{error}</p>}
      <div className="overflow-hidden rounded-lg border border-border-hairline">
        <table className="w-full table-fixed border-collapse">
          <colgroup>
            <col />
            <col className="w-[30%]" />
            <col className="w-[30%]" />
            <col className="w-10" />
          </colgroup>
          <thead className="bg-surface-inset/60">
            <tr className="text-left">
              <th className="px-3 py-2 type-label text-text-muted">Name</th>
              <th className="px-3 py-2 type-label text-text-muted">Sessions</th>
              <th className="px-3 py-2 type-label text-text-muted">Write runs</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {adding && (
              <tr className="border-t border-border-hairline bg-surface-active/40">
                <td colSpan={4} className="p-3">
                  <NewSecretForm layer={layer} lowerLabel={s.lowerLabel} suggestions={s.suggestions} prefill={prefill} onDone={() => setAdding(false)} />
                </td>
              </tr>
            )}
            {rows.length === 0 && !adding && (
              <tr>
                <td colSpan={4} className="p-4 type-body text-text-muted">
                  No secrets on {s.layerLabel} yet.
                </td>
              </tr>
            )}
            {rows.map((row) => {
              const state = runStateOf(row, s.lowerLabel)
              const managed = row.session?.source === 'managed'
              const open = editing?.name === row.name
              return (
                <Fragment key={row.name}>
                  <tr className={cn('border-t border-border-hairline align-top', open && 'bg-surface-active/40')}>
                    <td className="px-3 py-2.5 type-code break-all text-text-strong">{row.name}</td>
                    <EditCell
                      label={`Edit what sessions get for ${row.name}`}
                      active={open && editing.target === 'session'}
                      onEdit={s.canWrite && !managed ? () => edit(row.name, 'session') : undefined}
                    >
                      <SessionCell row={row} layer={layer} lowerLabel={s.lowerLabel} />
                    </EditCell>
                    <EditCell
                      label={`Edit what write runs get for ${row.name}`}
                      active={open && editing.target === 'run'}
                      onEdit={s.canWrite ? () => edit(row.name, 'run') : undefined}
                    >
                      <RunCell state={state} />
                    </EditCell>
                    <td className="py-1.5 pr-1.5 text-right">
                      {s.canWrite && !managed && (
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={`Delete ${row.name}`}
                          className="text-text-faint hover:text-status-failed"
                          onClick={() => clear(row, [...(row.session ? ['session' as const] : []), ...(row.run ? ['run' as const] : [])], `Deleted ${row.name} from ${s.layerLabel}`)}
                        >
                          <Trash2 />
                        </Button>
                      )}
                    </td>
                  </tr>
                  {open && (
                    <tr className="bg-surface-active/40">
                      <td colSpan={4} className="px-3 pb-3">
                        <p className="mb-1.5 type-meta text-text-body">
                          {editing.target === 'session' ? 'New value sessions get' : 'Value approved write runs get instead'} for{' '}
                          <span className="type-code text-text-strong">{row.name}</span>
                        </p>
                        <ValueEditor
                          label={`${row.name} ${editing.target === 'session' ? 'session' : 'write-run'} value`}
                          onSave={(v) => save(row.name, editing.target, v)}
                          onCancel={() => setEditing(null)}
                        />
                        {editing.target === 'run' && row.run && (row.session || row.sessionBelow) && (
                          <button
                            type="button"
                            className="mt-1.5 type-meta text-text-muted hover:text-text-strong hover:underline"
                            onClick={() => {
                              setEditing(null)
                              clear(row, ['run'], `${row.name}: write runs use the session value`)
                            }}
                          >
                            Or drop it: write runs use the session value
                          </button>
                        )}
                      </td>
                    </tr>
                  )}
                </Fragment>
              )
            })}
          </tbody>
        </table>
      </div>
    </div>
  )
}

function SessionCell({ row, layer, lowerLabel }: { row: SecretRow; layer: string; lowerLabel: string }) {
  if (!row.session) {
    return (
      <>
        <span className="type-meta text-text-muted">
          {row.sessionBelow ? (
            <>
              {lowerLabel}'s <span className="type-code">{row.sessionBelow.hint}</span>
            </>
          ) : (
            '—'
          )}
        </span>
        <div className="type-meta text-text-faint">{row.sessionBelow ? 'not set here' : 'runs only'}</div>
      </>
    )
  }
  const overridden = layer === 'org' && row.sessionAbove
  const sub = layer === 'user' && row.sessionBelow ? `overrides ${lowerLabel}` : overridden ? 'you override it' : ''
  return (
    <>
      <span className={cn('inline-flex items-center gap-1 type-code', overridden ? 'text-text-muted' : 'text-text-strong')}>
        {row.session.source === 'managed' && <Lock size={11} className="text-text-muted" aria-label="managed by infrastructure" />}
        {row.session.hint}
      </span>
      {sub && <div className="type-meta text-text-faint">{sub}</div>}
    </>
  )
}

function RunCell({ state }: { state: RunState }) {
  if (state.kind === 'own')
    return (
      <>
        <span className="type-code text-text-strong">{state.hint}</span>
        <div className="type-meta text-text-faint">sessions never see it</div>
      </>
    )
  if (state.kind === 'inherited')
    return (
      <>
        <span className="type-meta text-status-review">
          {state.from}'s <span className="type-code">{state.hint}</span>
        </span>
        <div className="type-meta text-text-faint">wins over your session value</div>
      </>
    )
  if (state.kind === 'same') return <span className="type-meta text-text-muted">Same as sessions</span>
  return <span className="type-meta text-text-faint">—</span>
}

// EditCell is a slot's cell; pressing it opens that slot's editor under the row.
function EditCell({ label, active, onEdit, children }: { label: string; active: boolean; onEdit?: () => void; children: React.ReactNode }) {
  if (!onEdit) return <td className="px-3 py-2.5">{children}</td>
  return (
    <td className="p-1">
      <button
        type="button"
        aria-label={label}
        aria-expanded={active}
        onClick={onEdit}
        className={cn(
          'group relative w-full rounded-md px-2 py-1.5 text-left transition-colors hover:bg-surface-hover',
          active && 'bg-surface-hover ring-1 ring-border-focus',
        )}
      >
        {children}
        <Pencil size={12} aria-hidden className="absolute top-2 right-2 text-text-faint opacity-0 group-hover:opacity-100" />
      </button>
    </td>
  )
}

function ValueEditor({ label, onSave, onCancel }: { label: string; onSave: (v: string) => void; onCancel: () => void }) {
  const [value, setValue] = useState('')
  return (
    <div className="flex min-w-0 items-center gap-1.5">
      <SecretInput
        autoFocus
        aria-label={label}
        placeholder="paste the value"
        className="h-8"
        value={value}
        onChange={(ev) => setValue(ev.target.value)}
        onKeyDown={(ev) => {
          if (ev.key === 'Enter' && value) onSave(value)
          if (ev.key === 'Escape') onCancel()
        }}
      />
      <Button size="sm" className="h-8" disabled={!value} onClick={() => onSave(value)}>
        Save
      </Button>
      <Button size="sm" variant="ghost" className="h-8" onClick={onCancel}>
        Cancel
      </Button>
    </div>
  )
}
