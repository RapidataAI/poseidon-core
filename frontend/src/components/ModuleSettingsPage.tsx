import { useId, useState } from 'react'
import { ApiError } from '@/api/client'
import { useSaveModuleSettings } from '@/api/hooks'
import type { ModuleSetting, ModuleSettings } from '@/api/types'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { timeAgo } from '@/lib/format'

// A draft holds what the reader changed since the last save: text, or null to reset.
type Draft = Record<string, string | null>

// ModuleSettingsPage is Settings › Modules › <module>: its editable settings, saved together.
export function ModuleSettingsPage({ module }: { module: ModuleSettings }) {
  const save = useSaveModuleSettings(module.id)
  const [draft, setDraft] = useState<Draft>({})
  const dirty = Object.keys(draft).length > 0
  const problems = (save.error instanceof ApiError ? save.error.body?.settings : undefined) as Record<string, string> | undefined

  function change(s: ModuleSetting, next: string | null | undefined) {
    save.reset()
    const current = s.saved ? s.saved.value : s.source === 'default' ? s.default : null
    setDraft((cur) => {
      const rest = Object.fromEntries(Object.entries(cur).filter(([key]) => key !== s.key))
      return next === undefined || next === current ? rest : { ...rest, [s.key]: next }
    })
  }

  return (
    <section>
      <h2 className="mb-1 type-heading text-text-strong">{module.title}</h2>
      <p className="mb-4 type-body text-text-muted">
        A save applies within half a minute. A value your deployment sets in Helm wins over one saved here.
      </p>
      {module.failed && (
        <p className="mb-2 type-meta text-status-failed">This module failed to start. Its settings can only be reset until it runs again.</p>
      )}
      <div className="divide-y divide-border-hairline rounded-lg border border-border-hairline">
        {module.settings.map((s) => (
          <SettingRow key={s.key} setting={s} draft={draft[s.key]} problem={problems?.[s.key]} failed={!!module.failed} saving={save.isPending} onChange={(v) => change(s, v)} />
        ))}
        {dirty && (
          <div className="flex flex-wrap items-center gap-2 p-3">
            <Button size="sm" disabled={save.isPending} onClick={() => save.mutate(draft, { onSuccess: () => setDraft({}) })}>
              {save.isPending ? 'Saving…' : 'Save'}
            </Button>
            <Button size="sm" variant="outline" disabled={save.isPending} onClick={() => (save.reset(), setDraft({}))}>
              Discard
            </Button>
            {save.error && (
              <p className="type-meta text-status-failed">{save.error instanceof ApiError ? save.error.message : 'Could not save. Please try again.'}</p>
            )}
          </div>
        )}
      </div>
    </section>
  )
}

function SettingRow({ setting: s, draft, problem, failed, saving, onChange }: {
  setting: ModuleSetting
  draft: string | null | undefined
  problem?: string
  failed: boolean
  saving: boolean
  onChange: (next: string | null | undefined) => void
}) {
  const id = useId()
  const inHelm = s.source === 'helm'
  const resetting = draft === null
  // Under a Helm value the control edits what is saved for later, shown once there is any.
  const ownText = draft ?? (resetting ? undefined : s.saved?.value)
  const text = ownText ?? s.default
  const bounds = boundsOf(s)

  return (
    <div className="grid gap-x-6 gap-y-2 p-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,16rem)]">
      <div className="flex min-w-0 flex-col gap-0.5">
        <label htmlFor={id} className="type-ui font-medium text-text-strong" title={s.key}>
          {s.label}
        </label>
        {(s.help || bounds) && <p className="type-meta text-text-muted">{[s.help, bounds].filter(Boolean).join(' ')}</p>}
        <p className="type-meta text-text-muted">{provenance(s, draft)}</p>
        {s.saved?.invalid && draft === undefined && (
          <p className="type-meta break-words text-status-failed">
            The saved value {s.saved.value} is ignored: {s.saved.invalid}.
          </p>
        )}
        {problem && <p className="type-meta break-words text-status-failed">{problem}</p>}
      </div>
      <div className="flex min-w-0 flex-col items-start gap-1.5 sm:items-end">
        {inHelm && (
          <p className="flex w-full items-baseline justify-between gap-3 rounded-md bg-surface-inset px-3 py-1.5">
            <span className="min-w-0 type-ui break-words text-text-body">{shown(s, s.value)}</span>
            <span className="flex-none type-meta text-text-muted">Set in Helm</span>
          </p>
        )}
        {(!inHelm || ownText !== undefined) && <Control id={id} setting={s} text={text} invalid={!!problem} disabled={failed || saving} onChange={onChange} />}
        {inHelm && ownText === undefined && !resetting && !failed && (
          <Button size="xs" variant="ghost" disabled={saving} onClick={() => onChange(s.value)}>
            Save a value for later
          </Button>
        )}
        {draft !== undefined ? (
          <Button size="xs" variant="ghost" disabled={saving} onClick={() => onChange(undefined)}>
            Undo change
          </Button>
        ) : (
          s.saved && (
            <Button size="xs" variant="ghost" disabled={saving} onClick={() => onChange(null)}>
              {inHelm ? 'Remove saved value' : 'Reset to default'}
            </Button>
          )
        )}
      </div>
    </div>
  )
}

function Control({ id, setting: s, text, invalid, disabled, onChange }: {
  id: string
  setting: ModuleSetting
  text: string
  invalid: boolean
  disabled: boolean
  onChange: (next: string) => void
}) {
  if (s.kind === 'bool') return <Switch label={s.label} checked={isOn(text)} disabled={disabled} onCheckedChange={(on) => onChange(String(on))} />
  if (s.kind === 'list' || s.kind === 'json') {
    const list = s.kind === 'list'
    return (
      <Textarea
        id={id}
        value={list ? text.split(',').map((x) => x.trimStart()).join('\n') : text}
        onChange={(e) => onChange(list ? e.target.value.replaceAll('\n', ',') : e.target.value)}
        placeholder={list ? 'None. One per line.' : undefined}
        aria-invalid={invalid}
        disabled={disabled}
        className={list ? 'min-h-9' : 'min-h-16 type-code'}
      />
    )
  }
  return (
    <Input
      id={id}
      value={text}
      onChange={(e) => onChange(e.target.value)}
      inputMode={s.kind === 'int' ? 'numeric' : undefined}
      placeholder={s.kind === 'duration' ? '30m, 4h' : undefined}
      aria-invalid={invalid}
      disabled={disabled}
    />
  )
}

function ago(at: string): string {
  const t = timeAgo(at)
  return t === 'just now' ? t : `${t} ago`
}

const isOn = (text: string) => ['1', 'true', 'yes', 'on'].includes(text.trim().toLowerCase())

function shown(s: ModuleSetting, text: string): string {
  if (s.kind === 'bool') return isOn(text) ? 'On' : 'Off'
  if (s.kind === 'list') return text.split(',').map((x) => x.trim()).filter(Boolean).join(', ') || 'None'
  return text || 'Empty'
}

function boundsOf(s: ModuleSetting): string {
  if (s.kind === 'list') return s.max ? `At most ${s.max}.` : ''
  // Nobody expects a count below 0; saying so is noise.
  const min = s.min === '0' ? undefined : inWords(s.min)
  const max = inWords(s.max)
  if (min && max) return `From ${min} to ${max}.`
  return min ? `At least ${min}.` : max ? `At most ${max}.` : ''
}

// inWords is a bound as a person says it: 1m is "1 minute"; a number stays.
function inWords(bound?: string): string | undefined {
  const m = /^(\d+)([smh])$/.exec(bound ?? '')
  if (!m) return bound
  return `${m[1]} ${{ s: 'second', m: 'minute', h: 'hour' }[m[2] as 's' | 'm' | 'h']}${m[1] === '1' ? '' : 's'}`
}

function provenance(s: ModuleSetting, draft: string | null | undefined): string {
  if (s.source === 'helm' && draft === null) return 'The saved value goes away when you save.'
  if (s.source === 'helm') return s.saved || draft != null ? 'The saved value takes effect once Helm stops setting it.' : ''
  if (draft === null) return 'Goes back to the default when you save.'
  if (draft !== undefined || s.source === 'saved') {
    const by = draft === undefined && s.saved ? `Changed ${s.saved.by ? `by ${s.saved.by} ` : ''}${ago(s.saved.at)}. ` : ''
    return `${by}Default: ${shown(s, s.default)}.`
  }
  return s.saved?.invalid ? `Using the default, ${shown(s, s.default)}.` : 'Using the default.'
}
