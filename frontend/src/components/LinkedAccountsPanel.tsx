import { KeyRound, Link2Off } from 'lucide-react'
import { useLinkCode, useLinkedAccounts, useUnlinkAccount } from '@/api/hooks'
import type { LinkedAccount } from '@/api/types'
import { Button } from '@/components/ui/button'
import { actLater, usePendingIds } from '@/lib/pendingAction'

import { MODULES } from '@/modules/registry'

const UNLINKING = 'unlink-account'

const KIND_LABELS: Record<string, string> = { oidc: 'Sign-in', github: 'GitHub' }

function accountKindLabel(kind: string) {
  if (Object.hasOwn(KIND_LABELS, kind)) return KIND_LABELS[kind]
  for (const m of MODULES) {
    if (m.accountLabels && Object.hasOwn(m.accountLabels, kind)) return m.accountLabels[kind]
  }
  return MODULES.find((m) => m.id === kind)?.title ?? kind
}
const accountId = (a: LinkedAccount) => `${a.kind}\u0000${a.issuer}\u0000${a.externalId}`

// LinkCode draws a code the person sends from the account they want linked, proving it is theirs.
function LinkCode() {
  const draw = useLinkCode()
  const drawn = draw.data
  return (
    <div className="mb-4 flex flex-wrap items-center gap-3 rounded-lg border border-border-hairline p-4">
      {drawn ? (
        <p className="min-w-0 flex-1 type-body text-text-strong">
          Send <code className="type-code">link {drawn.code}</code> to Poseidon from the account you want to link. It works once, until{' '}
          {new Date(drawn.expiresAt).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}.
        </p>
      ) : (
        <p className="min-w-0 flex-1 type-body text-text-muted">
          {draw.error ? 'Could not make a link code.' : 'Link a chat account by sending Poseidon a one-time code from it.'}
        </p>
      )}
      <Button size="sm" variant={drawn ? 'ghost' : 'default'} disabled={draw.isPending} onClick={() => draw.mutate()}>
        <KeyRound className="size-4" /> {drawn ? 'New code' : 'Get a link code'}
      </Button>
    </div>
  )
}

// LinkedAccountsPanel lists the accounts Poseidon knows the signed-in person by. A channel acts only
// for an account linked here; unlinking (undoable) makes it a stranger again. The sign-in stays.
export function LinkedAccountsPanel() {
  const { data: accounts, isLoading, error } = useLinkedAccounts()
  const unlink = useUnlinkAccount()
  const pending = usePendingIds(UNLINKING)

  if (isLoading) return <p className="type-meta text-text-muted">Loading…</p>
  if (error) return <p className="type-meta text-status-failed">Could not load your linked accounts.</p>
  const shown = (accounts ?? []).filter((a) => !pending.has(accountId(a)))

  return (
    <>
      <LinkCode />
      <ul className="divide-y divide-border-hairline rounded-lg border border-border-hairline">
        {shown.map((a) => (
          <li key={accountId(a)} className="flex items-center gap-3 px-4 py-3">
            <div className="min-w-0 flex-1">
              <p className="truncate type-ui font-medium text-text-strong">{a.label || a.externalId}</p>
              <p className="truncate type-meta text-text-muted">
                {accountKindLabel(a.kind)} · {a.issuer}
              </p>
            </div>
            {!a.signIn && (
              <Button
                variant="ghost"
                size="sm"
                onClick={() =>
                  actLater(UNLINKING, [accountId(a)], `Unlinked ${accountKindLabel(a.kind)} account ${a.label || a.externalId}`, () => unlink.mutateAsync(a))
                }
              >
                <Link2Off className="size-4" /> Unlink
              </Button>
            )}
          </li>
        ))}
        {shown.length === 0 && <li className="px-4 py-3 type-meta text-text-muted">No linked accounts.</li>}
      </ul>
    </>
  )
}
