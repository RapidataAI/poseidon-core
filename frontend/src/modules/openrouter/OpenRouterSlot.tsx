import { useState } from 'react'
import { Check, Trash2 } from 'lucide-react'
import {
  useCredentials,
  useRemoveCredential,
  useRemoveSharedCredential,
  useSaveCredential,
  useSaveSharedCredential,
  useSharedCredentials,
} from '@/api/hooks'
import { Slot } from '@/components/CredentialsPanel'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

// OpenRouterSlot is the OpenCode harness's model credential, and the one slot
// with two tiers: a personal key, and the deployment-wide key an admin installs
// for everyone else. Both are rendered here rather than on a separate admin page
// because the question a reader arrives with — "can I start an OpenCode session,
// and whose money does it spend" — is answered by the two together.
export function OpenRouterSlot({ highlight }: { highlight?: boolean }) {
  const { data: creds } = useCredentials()
  const save = useSaveCredential()
  const remove = useRemoveCredential()
  const shared = useSharedCredentials()
  const [token, setToken] = useState('')

  const hasPersonal = creds?.hasOpenRouter
  const hasShared = shared.data?.hasOpenRouter
  // A personal key overrides the shared one for every session this user starts,
  // so "covered by the shared key" is only true while they have none.
  const covered = hasPersonal || hasShared

  return (
    <Slot
      title="OpenRouter"
      present={covered}
      presentLabel={hasPersonal ? 'your key' : 'shared key'}
      highlight={highlight}
      onRemove={hasPersonal ? () => remove.mutate('openrouter') : undefined}
    >
      <div className="flex gap-2">
        <Input
          type="password"
          value={token}
          onChange={(e) => setToken(e.target.value)}
          placeholder="sk-or-v1-… (openrouter.ai/settings/keys)"
          className="type-code"
        />
        <Button
          disabled={!token.trim() || save.isPending}
          onClick={() =>
            save.mutate({ kind: 'openrouter', token: token.trim() }, { onSuccess: () => setToken('') })
          }
        >
          Save
        </Button>
      </div>
      <p className="mt-3 type-meta text-text-muted">
        The OpenCode agent bills every turn to OpenRouter.{' '}
        {hasPersonal
          ? 'Your own key pays for the sessions you start.'
          : hasShared
            ? 'Your sessions run on the shared team key. Add your own here to bill them to your account instead.'
            : 'No key is available yet — add one here, or ask an admin to install the shared one below.'}
      </p>
      <SharedOpenRouterKey />
    </Slot>
  )
}

// SharedOpenRouterKey is the admin half of the OpenRouter slot. A non-admin sees
// the state (installed or not, and by whom) but no controls: hiding the section
// entirely would leave them unable to tell "nobody has set one" from "I am not
// allowed to see it", which is exactly the question they need answered before
// pasting a personal key.
function SharedOpenRouterKey() {
  const shared = useSharedCredentials()
  const save = useSaveSharedCredential()
  const remove = useRemoveSharedCredential()
  const [token, setToken] = useState('')

  if (shared.isError || !shared.data) return null
  const { hasOpenRouter, openRouterHint, setBy, canManage } = shared.data

  return (
    <div className="mt-3 rounded-lg border border-border-hairline bg-surface-inset/60 p-3">
      <div className="flex items-center gap-2">
        <span className="type-ui font-semibold text-text-strong">Shared team key</span>
        {hasOpenRouter && (
          <span className="inline-flex items-center gap-1 type-meta text-status-done">
            <Check size={11} /> {openRouterHint || 'installed'}
          </span>
        )}
        <div className="flex-1" />
        {hasOpenRouter && canManage && (
          <button
            onClick={() => remove.mutate('openrouter')}
            aria-label="Remove shared key"
            className="rounded p-1 text-text-faint hover:text-status-failed"
          >
            <Trash2 size={13} />
          </button>
        )}
      </div>

      {canManage ? (
        <>
          <div className="mt-2 flex gap-2">
            <Input
              type="password"
              value={token}
              onChange={(e) => setToken(e.target.value)}
              placeholder={hasOpenRouter ? 'Replace the shared key' : 'sk-or-v1-…'}
              className="type-code"
            />
            <Button
              disabled={!token.trim() || save.isPending}
              onClick={() =>
                save.mutate({ kind: 'openrouter', token: token.trim() }, { onSuccess: () => setToken('') })
              }
            >
              Save
            </Button>
          </div>
          <p className="mt-2 type-meta text-text-muted">
            Every OpenCode session started by someone without a personal key spends this account. Takes effect on
            each session's next container start.
          </p>
        </>
      ) : (
        <p className="mt-2 type-meta text-text-muted">
          {hasOpenRouter
            ? `Installed${setBy ? ` by ${setBy}` : ''}. Only an admin can change it.`
            : 'Not installed. Ask an admin to add one, or use your own key above.'}
        </p>
      )}
    </div>
  )
}
