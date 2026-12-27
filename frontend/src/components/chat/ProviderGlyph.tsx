import type { Harness, Provider } from '@/lib/providers'
import { harnessEntry, providerEntry } from '@/lib/agentCatalog'
import { UnknownGlyph } from '@/lib/agentGlyphs'

// The agent's own mark (lib/agentCatalog) for a harness or a provider id; an id this deployment
// does not serve gets a neutral one.
export function ProviderGlyph({
  provider,
  size = 16,
  className,
}: {
  provider: Provider | Harness
  size?: number
  className?: string
}) {
  const Glyph = harnessEntry(provider)?.Glyph ?? providerEntry(provider)?.Glyph ?? UnknownGlyph
  return <Glyph size={size} className={className} />
}
