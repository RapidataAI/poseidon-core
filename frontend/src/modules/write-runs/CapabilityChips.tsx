import { cn } from '@/lib/utils'
import { capabilityRendererContributions, safeCall } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'
import type { CapabilityRenderer } from '@/modules/types'
import type { RunCapability } from './types'

type Meta = (name: string) => RunCapability | undefined

// CapabilityChips renders a run's capabilities: module-contributed capabilityRenderers handle
// their matched capabilities, and everything else renders as chips.
export function CapabilityChips({
  capabilities,
  capMeta,
  compact = false,
  renderers = capabilityRendererContributions(),
}: {
  capabilities: string[]
  capMeta?: Meta
  compact?: boolean
  renderers?: CapabilityRenderer[]
}) {
  const matched = new Map<string, { renderer: CapabilityRenderer; caps: string[] }>()
  const other: string[] = []
  for (const c of capabilities) {
    const renderer = renderers.find((r) => safeCall(r.id, 'capabilityRenderers.match', () => r.match(c), false))
    if (renderer) {
      const bucket = matched.get(renderer.id)
      if (bucket) bucket.caps.push(c)
      else matched.set(renderer.id, { renderer, caps: [c] })
    } else {
      other.push(c)
    }
  }
  return (
    <div className={cn('flex flex-col gap-1.5', compact ? 'order-last min-w-0 basis-full pl-5' : 'mt-3')}>
      {[...matched.values()].map(({ renderer, caps }) => (
        <SlotBoundary
          key={renderer.id}
          moduleId={renderer.id}
          slot="CapabilityChips"
          fallback={
            <span className="flex flex-wrap gap-1">
              {caps.map((c) => (
                <OtherChip key={c} name={c} capMeta={capMeta} compact={compact} />
              ))}
            </span>
          }
        >
          <renderer.Chips capabilities={caps} compact={compact} capMeta={capMeta} />
        </SlotBoundary>
      ))}
      {other.length > 0 && (
        <span className="flex flex-wrap gap-1">
          {other.map((c) => (
            <OtherChip key={c} name={c} capMeta={capMeta} compact={compact} />
          ))}
        </span>
      )}
    </div>
  )
}

// OtherChip is a capability as proposed; its title carries the identity's worst case.
function OtherChip({ name, capMeta, compact }: { name: string; capMeta?: Meta; compact?: boolean }) {
  if (compact) {
    return <span className="rounded-full border border-border-hairline px-1.5 py-0.5 type-code leading-none text-text-muted">{name}</span>
  }
  const meta = capMeta?.(name.split('->')[0])
  return (
    <span
      title={meta ? `may: ${meta.summary ?? '—'}\nmust never: ${meta.neverDoes ?? '—'}` : undefined}
      className={cn(
        'rounded-full border px-2 py-0.5 type-code',
        name === 'noop'
          ? 'border-border-hairline bg-surface-card text-text-muted'
          : 'border-status-review/40 bg-status-review/10 text-status-review',
      )}
    >
      {name}
    </span>
  )
}
