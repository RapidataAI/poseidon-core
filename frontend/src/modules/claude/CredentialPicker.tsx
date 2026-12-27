import { useState } from 'react'
import { Check, KeyRound, Loader2, Star } from 'lucide-react'
import { useCredentials } from '@/api/hooks'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import type { LoginSwitchProps } from '@/modules/types'
import { useSetSessionCredentials } from './api'
import type { ClaudeUsage } from './types'

// CredentialPicker switches which of the viewer's own Claude tokens a session's pod mounts. Only the
// viewer's tokens are offered: a mounted token is readable from the session's terminal. Choosing one
// restarts a running pod so it takes effect.
export function CredentialPicker({
  name,
  currentTokenId,
  children,
  align = 'end',
}: {
  name: string
  currentTokenId?: string | null
  children: React.ReactNode
  align?: 'start' | 'center' | 'end'
}) {
  const [open, setOpen] = useState(false)
  const { data: creds } = useCredentials()
  const setCredentials = useSetSessionCredentials()
  const tokens = creds?.claudeTokens ?? []

  const choose = (tokenId: string) => {
    if (tokenId === currentTokenId) return setOpen(false)
    setCredentials.mutate({ name, tokenId }, { onSuccess: () => setOpen(false) })
  }
  const switching = setCredentials.isPending ? setCredentials.variables?.tokenId : undefined

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next)
        if (next) setCredentials.reset()
      }}
    >
      <PopoverTrigger asChild onClick={(e) => e.stopPropagation()} title="Switch Claude token">
        {children}
      </PopoverTrigger>
      <PopoverContent align={align} className="w-72 overflow-hidden p-0" onClick={(e) => e.stopPropagation()}>
        <div className="border-b border-border-hairline px-3 py-2 type-meta text-text-faint">
          Run on one of your Claude tokens — a running session restarts
        </div>
        <div className="scroll max-h-64 overflow-y-auto py-1">
          {tokens.map((t) => (
            <button
              key={t.id}
              onClick={() => choose(t.id)}
              disabled={setCredentials.isPending}
              className="flex w-full items-center gap-2.5 px-3 py-1.5 text-left hover:bg-surface-hover disabled:cursor-wait"
            >
              <KeyRound size={14} className="flex-none text-text-faint" />
              <span className="min-w-0 flex-1">
                <span className="block truncate type-ui text-text-body">{t.label || `${t.mode} ${t.id.slice(0, 6)}`}</span>
                <span className="flex items-center gap-1 truncate type-meta text-text-faint">
                  {usageLabel(creds?.claudeUsage?.[t.id]) || (t.mode === 'api-key' ? 'API key' : 'Subscription')}
                  {t.default && (
                    <>
                      {' · '}
                      <Star size={10} className="fill-current text-status-pending" /> default
                    </>
                  )}
                </span>
              </span>
              {switching === t.id ? (
                <Loader2 size={14} className="flex-none animate-spin text-text-faint" />
              ) : (
                t.id === currentTokenId && <Check size={14} className="flex-none text-primary" />
              )}
            </button>
          ))}
        </div>
        {setCredentials.isError && (
          <div className="border-t border-border-hairline px-3 py-2 type-meta text-status-failed">{setCredentials.error.message}</div>
        )}
        {tokens.length === 0 && (
          <div className="px-3 py-2 type-meta text-text-faint">Add a Claude token in Settings to run this session on it</div>
        )}
      </PopoverContent>
    </Popover>
  )
}

// ClaudeLoginSwitch opens the picker from a session's Claude login row.
export function ClaudeLoginSwitch({ vessel, login, children }: LoginSwitchProps) {
  return (
    <CredentialPicker name={vessel} currentTokenId={login.tokenId} align="end">
      {children}
    </CredentialPicker>
  )
}

// usageLabel is a token's last 5-hour and weekly readings, for picking the account with room left.
function usageLabel(u?: ClaudeUsage): string {
  const parts: string[] = []
  if (u?.fiveHour) parts.push(`5h ${Math.round(u.fiveHour.usedPercentage)}%`)
  if (u?.sevenDay) parts.push(`Week ${Math.round(u.sevenDay.usedPercentage)}%`)
  return parts.join(' · ')
}
