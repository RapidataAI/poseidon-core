import { RotateCcw } from 'lucide-react'
import { useSharedPolicy } from '@/api/hooks'
import type { SharedPolicyPatch, SharedPolicyResponse } from '@/api/types'
import { Switch } from '@/components/ui/switch'
import { isAllowed, listCapabilities, type CapabilityMeta } from '@/lib/sharedPolicy'
import { cn } from '@/lib/utils'

const onOff = (on: boolean) => (on ? 'On' : 'Off')

type Source = 'Yours' | 'Org default'

function describeSource(data: SharedPolicyResponse, key: string) {
  return { source: (data.overrides?.[key] !== undefined ? 'Yours' : 'Org default') as Source, resetValue: Boolean(data.defaults[key]) }
}

function SourceBadge({ source }: { source: Source }) {
  const own = source === 'Yours'
  return (
    <span
      className={cn(
        'rounded px-1.5 py-0.5 type-meta',
        own ? 'bg-primary/10 text-text-strong' : 'bg-surface-inset text-text-muted',
      )}
    >
      {source}
    </span>
  )
}

function ResetButton({
  label,
  target,
  value,
  onReset,
}: {
  label: string
  target: string
  value: boolean
  onReset: () => void
}) {
  const text = `Reset to ${target} (${onOff(value)})`
  return (
    <button
      type="button"
      onClick={onReset}
      aria-label={`Reset ${label} to ${target} (${onOff(value)})`}
      className="inline-flex items-center gap-0.5 rounded px-1 py-0.5 text-left type-meta text-text-muted hover:bg-surface-hover hover:text-text-strong"
    >
      <RotateCcw size={11} className="flex-none" /> {text}
    </button>
  )
}

export interface SharedAccessEditorProps {
  data?: SharedPolicyResponse
  isLoading?: boolean
  error?: Error | null
  saveError?: Error | null
  onPatch: (patch: SharedPolicyPatch) => void
}

export function SharedAccessEditor({
  data,
  isLoading,
  error,
  saveError,
  onPatch,
}: SharedAccessEditorProps) {
  if (isLoading && !data) return <p className="type-meta text-text-muted">Loading shared-access policy…</p>
  if (error && !data) return <p className="type-meta text-status-failed">{error.message}</p>
  if (!data) return null

  const bannerError = saveError ?? error
  const caps = listCapabilities(data)
  return (
    <div className="space-y-3">
      {bannerError && (
        <p role="alert" className="type-meta text-status-failed">
          {bannerError.message}
        </p>
      )}
      <PolicyTable data={data} caps={caps} onPatch={onPatch} />
      <p className="type-meta text-text-muted">
        Gateway checks update immediately; revoking personal secrets or packs on a running session requires a pod
        restart to clear already-delivered files.
      </p>
    </div>
  )
}

function PolicyTable({
  data,
  caps,
  onPatch,
}: {
  data: SharedPolicyResponse
  caps: CapabilityMeta[]
  onPatch: (patch: SharedPolicyPatch) => void
}) {
  return (
    <div className="overflow-hidden rounded-xl border border-border-hairline bg-surface-card">
      <table className="w-full table-fixed">
        <thead>
          <tr className="border-b border-border-hairline text-left">
            <th scope="col" className="px-3 py-2 type-label text-text-muted sm:px-4">
              Capability
            </th>
            <th scope="col" className="w-24 px-2 py-2 type-label text-text-muted sm:w-40">
              Organization
            </th>
            <th scope="col" className="w-28 px-3 py-2 type-label text-text-muted sm:w-44 sm:px-4">
              Yours
            </th>
          </tr>
        </thead>
        <tbody>
          {caps.map((c) => {
            const allowed = isAllowed(data, c.key)
            const { source, resetValue } = describeSource(data, c.key)
            return (
              <tr key={c.key} className="border-b border-border-hairline align-top last:border-b-0">
                <th scope="row" className="px-3 py-2.5 text-left font-normal sm:px-4">
                  <div className="break-words type-ui font-medium text-text-strong">{c.label}</div>
                  {c.description && <p className="mt-0.5 break-words type-meta text-text-muted">{c.description}</p>}
                </th>
                <td className="break-words px-2 py-2.5 type-meta text-text-muted">
                  {allowed ? onOff(Boolean(data.defaults[c.key])) : 'Off — set by your administrator'}
                </td>
                <td className="px-3 py-2.5 sm:px-4">
                  <div className="flex flex-col items-start gap-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Switch
                        checked={Boolean(data.effective[c.key])}
                        disabled={!allowed}
                        onCheckedChange={(next) => onPatch({ overrides: { [c.key]: next } })}
                        label={c.label}
                      />
                      {allowed && <SourceBadge source={source} />}
                    </div>
                    {allowed && source === 'Yours' && (
                      <ResetButton
                        label={c.label}
                        target="org default"
                        value={resetValue}
                        onReset={() => onPatch({ overrides: { [c.key]: null } })}
                      />
                    )}
                  </div>
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

export function UserSharedAccessPanel() {
  const { data, isLoading, error, update } = useSharedPolicy()
  return (
    <SharedAccessEditor
      data={data}
      isLoading={isLoading}
      error={error}
      saveError={update.error}
      onPatch={(patch) => update.mutate(patch)}
    />
  )
}
