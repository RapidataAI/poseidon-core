import { useState } from 'react'
import { Link } from 'react-router-dom'
import { ChevronDown, ChevronRight, Loader2, Lock } from 'lucide-react'
import type { SharedPolicyResponse } from '@/api/types'
import type { SharedPolicyState } from './session'
import { Switch } from '@/components/ui/switch'
import { Button } from '@/components/ui/button'
import { useHoldActions } from '@/lib/pendingAction'
import { isAllowed, listCapabilities, type CapabilityMeta } from '@/lib/sharedPolicy'
import { displayName, type ChatPeople } from '../chatRowActions'
import { describeSession, GROUPS, joinNames, listOffCapabilities, loadedFilesOutliveOff, RUNNING_POD_KEYS } from './session'
import { PendingPanel } from './SessionRow'

const NAMES_SHOWN = 3

export function SessionPage({ people, policy, onClose }: { people: ChatPeople; policy: SharedPolicyState; onClose: () => void }) {
  const state = describeSession(people, policy)
  const pending = state.kind === 'pending'
  // Reviewing limits holds a first editor's window, which only Undo or leaving the page lets run again.
  useHoldActions(pending)
  const vessel = people.vessel
  const shared = !!vessel?.shared
  const restart = (shared || pending) && !!policy.data && loadedFilesOutliveOff(policy.data)
  return (
    <div className="flex flex-col gap-5 px-5 pb-5 pt-4">
      {state.kind === 'pending' && (
        <div className="sticky top-0 z-10 -mx-5 -mt-4 bg-surface-panel px-5 pb-1 pt-4">
          <PendingPanel state={state} people={people} onRetry={() => void policy.refetch()} />
        </div>
      )}
      <div className="flex flex-col gap-2">
        <p className="type-body text-text-body">
          {shared ? (
            <>
              <span className="font-semibold text-text-strong">Shared session.</span> Editors drive the agent with your account,
              minus what's switched off below. This stays on for this session.
            </>
          ) : pending ? (
            'Switch anything back on now and it applies from the start.'
          ) : (
            <>
              <span className="font-semibold text-text-strong">Private session.</span> Nothing below applies until you add an editor.
            </>
          )}
        </p>
        <OtherEditors people={people} />
        {!!vessel?.childVessels && <p className="type-meta text-text-muted">Limits apply to this session only.</p>}
        {restart && <p className="type-meta text-text-muted">Secrets and packs it already loaded stay until you restart the session.</p>}
      </div>
      <Limits policy={policy} />
      <Link
        to="/settings/sharing"
        onClick={onClose}
        className="flex w-fit items-center gap-1 type-meta text-text-muted hover:text-text-strong"
      >
        Change your defaults in Settings
        <ChevronRight size={13} />
      </Link>
    </div>
  )
}

function OtherEditors({ people }: { people: ChatPeople }) {
  const [all, setAll] = useState(false)
  const names = people.vesselPeople.map(displayName)
  if (names.length === 0) return null
  const hidden = names.length - NAMES_SHOWN
  return (
    <p className="type-meta text-text-muted">
      Also editing through other chats:{' '}
      {all || hidden <= 0 ? (
        joinNames(names, names.length)
      ) : (
        <>
          {names.slice(0, NAMES_SHOWN).join(', ')}{' '}
          <button type="button" onClick={() => setAll(true)} className="font-medium text-text-strong hover:underline">
            +{hidden}
          </button>
        </>
      )}
    </p>
  )
}

function Limits({ policy }: { policy: SharedPolicyState }) {
  const { data, isLoading } = policy
  if (isLoading && !data) {
    return (
      <p className="flex items-center gap-2 type-ui text-text-muted">
        <Loader2 size={14} className="animate-spin" /> Checking this session…
      </p>
    )
  }
  if (!data) {
    return (
      <div role="alert" className="flex items-center gap-2 type-ui text-status-failed">
        Couldn't load this session's limits
        <Button size="xs" variant="ghost" onClick={() => void policy.refetch()}>
          Retry
        </Button>
      </div>
    )
  }
  return <CapLists data={data} policy={policy} />
}

// CapLists buckets capabilities by whether they were on when the page opened, so flipping a switch never moves
// the row under the pointer; reopening the page regroups them.
function CapLists({ data, policy }: { data: SharedPolicyResponse; policy: SharedPolicyState }) {
  const [showOn, setShowOn] = useState(false)
  const [wasOn] = useState(() => ({ ...data.effective }))
  const caps = listCapabilities(data)
  const allowed = caps.filter((c) => isAllowed(data, c.key))
  const onAtOpen = (c: CapabilityMeta) => Boolean(wasOn[c.key] ?? data.effective[c.key])
  const offList = allowed.filter((c) => !onAtOpen(c))
  const onList = allowed.filter(onAtOpen)
  const locked = caps.filter((c) => !isAllowed(data, c.key))
  const { update } = policy
  const patch = (key: string, value: boolean | null) => update.mutate({ overrides: { [key]: value } })
  return (
    <section aria-label="Off while shared" className="flex flex-col gap-2">
      <div className="flex items-baseline justify-between gap-3">
        <h3 className="type-heading text-text-strong">Off while shared</h3>
        <span className="type-meta text-text-muted">{listOffCapabilities(data).length} off</span>
      </div>
      {policy.isRefetchError && (
        <p className="flex items-center gap-1 type-meta text-text-muted">
          Couldn't refresh
          <Button size="xs" variant="ghost" onClick={() => void policy.refetch()}>
            Retry
          </Button>
        </p>
      )}
      {update.error && (
        <p role="alert" className="type-meta text-status-failed">
          Couldn't save: {update.error.message}
        </p>
      )}
      <CapGroups caps={offList} data={data} onPatch={patch} />
      {locked.length > 0 && <LockedList caps={locked} />}
      {onList.length > 0 && (
        <>
          <button
            type="button"
            aria-expanded={showOn}
            onClick={() => setShowOn((v) => !v)}
            className="flex w-fit items-center gap-1 rounded py-1 type-ui font-medium text-text-muted hover:text-text-strong"
          >
            {showOn ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
            {showOn ? 'Hide' : 'Show'} what stays on ({onList.length})
          </button>
          {showOn && <CapGroups caps={onList} data={data} onPatch={patch} />}
        </>
      )}
    </section>
  )
}

function CapGroups({
  caps,
  data,
  onPatch,
}: {
  caps: CapabilityMeta[]
  data: SharedPolicyResponse
  onPatch: (key: string, value: boolean | null) => void
}) {
  return (
    <div className="flex flex-col gap-3">
      {GROUPS.map((g) => {
        const rows = caps.filter((c) => c.group === g.id)
        if (rows.length === 0) return null
        return (
          <div key={g.id}>
            <div className="pb-1 type-label text-text-faint">{g.title}</div>
            <ul className="divide-y divide-border-hairline rounded-lg border border-border-hairline bg-surface-card">
              {rows.map((c) => (
                <CapRow key={c.key} cap={c} data={data} onPatch={onPatch} />
              ))}
            </ul>
          </div>
        )
      })}
    </div>
  )
}

function CapRow({
  cap,
  data,
  onPatch,
}: {
  cap: CapabilityMeta
  data: SharedPolicyResponse
  onPatch: (key: string, value: boolean | null) => void
}) {
  const changed = data.overrides?.[cap.key] !== undefined
  const yours = !changed && data.userOverrides?.[cap.key] !== undefined && data.userOverrides[cap.key] !== Boolean(data.defaults[cap.key])
  const on = Boolean(data.effective[cap.key])
  return (
    <li className="flex items-start gap-3 px-3 py-2.5">
      <div className="min-w-0 flex-1">
        <div className="type-ui font-medium text-text-strong">{cap.label}</div>
        {cap.description && <p className="type-meta text-text-muted">{cap.description}</p>}
        {changed && (
          <p className="mt-0.5 type-meta text-text-body">
            <span className="text-primary">Set for this session</span>
            {' · '}
            <button
              type="button"
              onClick={() => onPatch(cap.key, null)}
              aria-label={`Reset ${cap.label}`}
              className="font-medium text-text-muted hover:text-text-strong hover:underline"
            >
              Reset
            </button>
          </p>
        )}
        {yours && <p className="mt-0.5 type-meta text-text-faint">From your defaults</p>}
        {changed && on && RUNNING_POD_KEYS.includes(cap.key) && (
          <p className="mt-0.5 type-meta text-text-faint">Takes effect after the session restarts.</p>
        )}
      </div>
      <Switch checked={on} onCheckedChange={(next) => onPatch(cap.key, next)} label={cap.label} />
    </li>
  )
}

// LockedList is what the organization keeps off: visible so nobody hunts for it, quiet because nobody here can change it.
function LockedList({ caps }: { caps: CapabilityMeta[] }) {
  return (
    <div>
      <div className="flex items-center gap-1.5 pb-1 type-label text-text-faint">
        <Lock size={11} /> Off for your organization
      </div>
      <ul className="flex flex-wrap gap-1.5">
        {caps.map((c) => (
          <li key={c.key} title={c.description} className="rounded-md bg-surface-inset px-2 py-1 type-meta text-text-muted">
            {c.label}
          </li>
        ))}
      </ul>
    </div>
  )
}
