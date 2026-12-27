import { useId, useState } from 'react'
import { SecretInput } from '@/components/SecretInput'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NAME, errorText, toName, useSecretSlot } from '@/lib/secretRows'
import { cn } from '@/lib/utils'

// NewSecretForm names a secret on one layer and fills both of its slots: what sessions get, and
// whether write runs get the same or their own value.
export function NewSecretForm({
  layer,
  lowerLabel,
  suggestions,
  prefill = '',
  onDone,
}: {
  layer: string
  lowerLabel: string
  suggestions: string[]
  prefill?: string
  onDone: () => void
}) {
  const slot = useSecretSlot(layer)
  const list = useId()
  const [name, setName] = useState(prefill)
  const [session, setSession] = useState('')
  const [ownRun, setOwnRun] = useState(false)
  const [run, setRun] = useState('')
  const [error, setError] = useState<string | null>(null)
  const inherited = suggestions.includes(name)
  const ok = NAME.test(name) && (ownRun ? run !== '' : session !== '') && !slot.busy

  let sessionNote = ''
  if (session === '' && inherited) sessionNote = `Left empty, sessions keep ${lowerLabel}'s value.`
  else if (session === '' && ownRun) sessionNote = 'Left empty, only write runs get it.'

  async function submit() {
    setError(null)
    try {
      if (session) await slot.save(name, 'session', session)
      if (ownRun) await slot.save(name, 'run', run)
      onDone()
    } catch (e) {
      setError(errorText(e))
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <Field label="Name">
        <Input autoFocus aria-label="Name" placeholder="DATABASE_URL" list={list} className="type-code" value={name} onChange={(ev) => setName(toName(ev.target.value))} />
        <datalist id={list}>
          {suggestions.map((n) => (
            <option key={n} value={n} label={`set on ${lowerLabel}`} />
          ))}
        </datalist>
        {inherited && <p className="type-meta text-text-muted">{lowerLabel} sets this too; yours wins in your sessions.</p>}
      </Field>
      <Field label="Sessions get">
        <SecretInput aria-label="Value for sessions" placeholder={inherited ? `empty keeps ${lowerLabel}'s` : 'paste the value'} value={session} onChange={(ev) => setSession(ev.target.value)} />
        {sessionNote && <p className="type-meta text-text-muted">{sessionNote}</p>}
      </Field>
      <Field label="Write runs get">
        <div role="radiogroup" aria-label="Write runs get" className="grid grid-cols-2 gap-1 rounded-lg bg-surface-inset p-1">
          {(
            [
              [false, 'The same value'],
              [true, 'Their own value'],
            ] as const
          ).map(([v, text]) => (
            <button
              key={text}
              type="button"
              role="radio"
              aria-checked={ownRun === v}
              onClick={() => setOwnRun(v)}
              className={cn(
                'rounded-md px-3 py-1.5 type-ui transition-colors',
                ownRun === v ? 'bg-surface-active font-medium text-primary shadow-sm ring-1 ring-border-hairline' : 'text-text-muted hover:text-text-strong',
              )}
            >
              {text}
            </button>
          ))}
        </div>
        {ownRun && <SecretInput aria-label="Value for write runs" placeholder="e.g. a token that can write" value={run} onChange={(ev) => setRun(ev.target.value)} />}
        <p className="type-meta text-text-muted">{ownRun ? 'Approved write runs get this instead; sessions never see it.' : 'Approved write runs carry the session value.'}</p>
      </Field>
      {error && <p className="type-meta text-status-failed">{error}</p>}
      <div className="flex justify-end gap-2">
        <Button variant="ghost" size="sm" onClick={onDone}>
          Cancel
        </Button>
        <Button size="sm" disabled={!ok} onClick={submit}>
          Save secret
        </Button>
      </div>
    </div>
  )
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-1.5">
      <span className="type-label text-text-muted">{label}</span>
      {children}
    </div>
  )
}
