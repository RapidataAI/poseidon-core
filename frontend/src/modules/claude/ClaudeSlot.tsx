import { useState } from 'react'
import { useCredentials } from '@/api/hooks'
import { Slot } from '@/components/CredentialsPanel'
import { LoginRow } from '@/components/LoginRow'
import type { UsageWindow } from '@/components/UsageBars'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useAddClaudeToken, useMakeDefaultClaudeToken, useRemoveClaudeCredential, useRemoveClaudeToken, useUpdateClaudeToken } from './api'
import type { ClaudeToken, ClaudeUsage } from './types'

// ClaudeSlot manages the caller's Claude tokens: the starred one is the default every new session mounts,
// and a session's Logins switches it to another.
export function ClaudeSlot({ highlight }: { highlight: boolean }) {
  const { data: creds } = useCredentials()
  const add = useAddClaudeToken()
  const remove = useRemoveClaudeCredential()
  const [token, setToken] = useState('')
  const [label, setLabel] = useState('')
  const [err, setErr] = useState('')

  const tokens = creds?.claudeTokens ?? []

  return (
    <Slot
      title="Claude"
      present={creds?.hasClaude}
      presentLabel={tokens.length > 1 ? `${tokens.length} tokens` : creds?.claudeMode || 'saved'}
      highlight={highlight}
      onRemove={creds?.hasClaude ? () => remove.mutate() : undefined}
    >
      {tokens.length > 0 && (
        <div className="mb-3 space-y-1.5">
          {tokens.map((t) => (
            <ClaudeTokenRow key={t.id} token={t} usage={creds?.claudeUsage?.[t.id]} />
          ))}
        </div>
      )}
      <div className="flex gap-2">
        <Input
          type="password"
          value={token}
          onChange={(e) => setToken(e.target.value)}
          placeholder="sk-ant-oat… (OAuth) or sk-ant-api… (API key)"
          className="type-code"
        />
        <Input value={label} onChange={(e) => setLabel(e.target.value)} placeholder="label" className="w-28 type-ui" />
        <Button
          disabled={!token.trim() || add.isPending}
          onClick={() => {
            setErr('')
            add.mutate(
              { token: token.trim(), label: label.trim() || undefined },
              {
                onSuccess: () => {
                  setToken('')
                  setLabel('')
                },
                onError: (e: Error) => setErr(e.message || 'Could not save this token'),
              },
            )
          }}
        >
          Add
        </Button>
      </div>
      {err && <p className="mt-2 type-meta text-status-failed">{err}</p>}
      <p className="mt-2 type-meta text-text-muted">
        {creds?.claudeSelection === 'draw'
          ? 'Your deployment picks the key for new sessions; the starred token is the fallback.'
          : tokens.length > 1
            ? 'New sessions use the starred token. Switch one session to another token from its Logins in the chat details.'
            : 'Add more tokens to run some sessions on another Claude account; you pick which one per session.'}
      </p>
    </Slot>
  )
}

// ClaudeTokenRow is one token: its label, renamed on click, its billing flavor, star and usage.
function ClaudeTokenRow({ token, usage }: { token: ClaudeToken; usage?: ClaudeUsage }) {
  const update = useUpdateClaudeToken()
  const makeDefault = useMakeDefaultClaudeToken()
  const remove = useRemoveClaudeToken()
  return (
    <LoginRow
      label={token.label || `${token.mode} ${token.id.slice(0, 6)}`}
      mode={token.mode}
      isDefault={!!token.default}
      onMakeDefault={() => makeDefault.mutate(token.id)}
      onRemove={() => remove.mutate(token.id)}
      onRename={(label) => update.mutate({ id: token.id, label })}
      usage={usage && claudeUsageWindows(usage)}
      observedAt={usage?.observedAt}
    />
  )
}

function claudeUsageWindows(u: ClaudeUsage): UsageWindow[] {
  const out: UsageWindow[] = []
  if (u.fiveHour) out.push({ label: '5h', usedPercent: u.fiveHour.usedPercentage, resetsAt: u.fiveHour.resetsAt })
  if (u.sevenDay) out.push({ label: 'Week', usedPercent: u.sevenDay.usedPercentage, resetsAt: u.sevenDay.resetsAt })
  return out
}
