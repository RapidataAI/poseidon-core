import { useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useCredentials } from '@/api/hooks'
import { Slot } from '@/components/CredentialsPanel'
import { Button } from '@/components/ui/button'
import { GITHUB_AUTHORIZE_URL, useDisconnectGitHub } from './api'
import './types'

// GitHubCredentialSlot connects or disconnects the caller's GitHub App OAuth account.
export function GitHubCredentialSlot({ highlight }: { highlight: boolean }) {
  const { data: creds } = useCredentials()
  const disconnect = useDisconnectGitHub()
  const [params] = useSearchParams()
  const [err, setErr] = useState('')

  const outcome = params.get('github')
  const installURL = params.get('install')
  const present = !!creds?.hasGitHub
  const login = creds?.githubLogin
  const sourceLabel = creds?.githubSource === 'oauth' ? 'GitHub App' : creds?.githubSource === 'pat' ? 'token' : ''
  const presentLabel = login ? `@${login}` : sourceLabel || 'connected'

  const handleDisconnect = () => {
    setErr('')
    disconnect.mutate(undefined, {
      onError: (e: Error) => setErr(e.message || 'Could not disconnect GitHub'),
    })
  }

  return (
    <Slot
      title="GitHub"
      present={present}
      presentLabel={presentLabel}
      highlight={highlight}
      onRemove={present ? handleDisconnect : undefined}
    >
      {outcome === 'connected' && (
        <p className="mb-2 type-meta text-status-done">GitHub account connected.</p>
      )}
      {outcome === 'no-installation' && (
        <p className="mb-2 type-meta text-status-waiting">
          GitHub account connected, but the GitHub App is not installed on any repository you can access.
          {installURL && (
            <>
              {' '}
              <a href={installURL} target="_blank" rel="noreferrer" className="underline">
                Install the GitHub App
              </a>
            </>
          )}
        </p>
      )}
      {outcome === 'taken' && (
        <p className="mb-2 type-meta text-status-failed">
          This GitHub account is linked to another person in Poseidon. Sign in to GitHub as your own account and connect again.
        </p>
      )}
      {outcome === 'other-linked' && (
        <p className="mb-2 type-meta text-status-failed">
          You already linked another GitHub account. Unlink it in Settings › Profile › Linked accounts, then connect again.
        </p>
      )}
      {outcome === 'failed' && (
        <p className="mb-2 type-meta text-status-failed">
          GitHub authorization did not complete. Try connecting again.
        </p>
      )}

      <div className="flex flex-wrap items-center gap-2">
        {creds?.githubAppAvailable && (
          <Button asChild variant={present ? 'outline' : 'default'}>
            <a href={GITHUB_AUTHORIZE_URL}>{present ? 'Reconnect GitHub' : 'Connect GitHub'}</a>
          </Button>
        )}
        {present && (
          <Button variant="outline" disabled={disconnect.isPending} onClick={handleDisconnect}>
            Disconnect
          </Button>
        )}
      </div>

      {!present && !creds?.githubAppAvailable && (
        <p className="mt-2 type-meta text-text-muted">
          GitHub App OAuth is not configured on this gateway.
        </p>
      )}
      {err && <p className="mt-2 type-meta text-status-failed">{err}</p>}
      <p className="mt-2 type-meta text-text-muted">
        Used to open pull requests under your GitHub account and scope workload tokens to your repositories.
      </p>
    </Slot>
  )
}
