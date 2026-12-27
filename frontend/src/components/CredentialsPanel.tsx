import { useCallback, useState } from 'react'
import { Check, Trash2 } from 'lucide-react'
import { useCredentials } from '@/api/hooks'
import type { CredentialSlotEntry } from '@/modules/types'
import { agentCatalog } from '@/lib/agentCatalog'
import { CredentialTabs } from '@/components/CredentialTabs'
import { credentialTabs, type CredentialCard } from '@/lib/credentialTabs'
import { CredentialAttentionBridge } from '@/modules/HookIsolation'
import { SlotBoundary } from '@/modules/SlotBoundary'
import { cn } from '@/lib/utils'

// Renders the module credential slots for Settings and the 428 dialog;
// per-user credentials switched off (501) show a notice instead.
export function CredentialsPanel({
  highlight,
  slots = agentCatalog().credentials,
}: {
  highlight?: string
  slots?: CredentialSlotEntry[]
}) {
  const { isError } = useCredentials()
  const ordered = [...slots].sort((a, b) => a.order - b.order)
  const [attentionMap, setAttentionMap] = useState<Record<string, boolean>>({})
  const onAttention = useCallback((id: string, value: boolean) => {
    setAttentionMap((prev) => (prev[id] === value ? prev : { ...prev, [id]: value }))
  }, [])

  if (isError) {
    return (
      <p className="rounded-lg border border-border-hairline bg-surface-inset p-4 type-body text-text-muted">
        Per-user credentials are disabled on this gateway, so no session can start.
      </p>
    )
  }

  const moduleCards = ordered.map(({ id, kind, tabLabel, callbackParam, order, Slot: ModuleSlot }) => ({
    id,
    kind: kind ?? ('agent' as const),
    tabLabel,
    callbackParam,
    order,
    attention: !!attentionMap[id],
    node: (
      <SlotBoundary moduleId={id} slot="CredentialSlot" resetKey={id}>
        <ModuleSlot highlight={highlight === id} />
      </SlotBoundary>
    ),
  }))
  const agentCards: CredentialCard[] = moduleCards.filter((c) => c.kind === 'agent')
  const accountCards: CredentialCard[] = moduleCards.filter((c) => c.kind === 'account')
  const cards: CredentialCard[] = [...agentCards, ...accountCards]
  return (
    <>
      <CredentialAttentionBridge slots={ordered} onAttention={onAttention} />
      <CredentialTabs tabs={credentialTabs(cards)} cards={cards} highlight={highlight} />
    </>
  )
}

// Slot is one credential's frame; an agent's slot renders inside one too.
export function Slot({
  title,
  present,
  presentLabel,
  highlight,
  onRemove,
  children,
}: {
  title: string
  present?: boolean
  presentLabel?: string
  highlight?: boolean
  onRemove?: () => void
  children: React.ReactNode
}) {
  return (
    <div
      className={cn(
        'rounded-xl border bg-surface-card p-4',
        highlight ? 'border-border-focus ring-1 ring-border-focus' : 'border-border-hairline',
      )}
    >
      <div className="mb-2 flex items-center gap-2">
        <span className="type-heading text-text-strong">{title}</span>
        {present && (
          <span className="inline-flex items-center gap-1 type-meta text-status-done">
            <Check size={12} /> {presentLabel || 'saved'}
          </span>
        )}
        <div className="flex-1" />
        {present && onRemove && (
          <button onClick={onRemove} aria-label="Remove" className="rounded p-1 text-text-faint hover:text-status-failed">
            <Trash2 size={14} />
          </button>
        )}
      </div>
      {children}
    </div>
  )
}
