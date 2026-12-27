import type { PackEntry } from '@/api/types'

export type LayerKind = PackEntry['scope']

// A layer is one pack seen as a Settings page: what it adds to the sessions that load it.
export interface Layer {
  slug: string
  pack: PackEntry
  kind: LayerKind
  label: string
  // SecretEntry.layer's spelling of the same layer; platform has none.
  secretKey: string
}

const ORDER: LayerKind[] = ['user', 'org', 'platform']

// layerSlug is the Settings URL segment of a pack, or of a secrets layer ("user", "org").
export function layerSlug(pack: string): string {
  if (pack === 'user' || pack.startsWith('user/')) return 'you'
  if (pack === 'platform') return 'platform'
  return 'org'
}

// packRevisionHref opens a pack's history at one revision: its diff, and Approve/Reject while it is a proposal.
export function packRevisionHref(pack: string, rev: number): string {
  return `/settings/${layerSlug(pack)}?history=${encodeURIComponent(pack)}&rev=${rev}`
}

// isLayerSlug says whether a Settings section is a layer's page rather than a rail entry of its own.
export function isLayerSlug(slug: string): boolean {
  return slug === 'you' || slug === 'org' || slug === 'platform'
}

function title(s: string): string {
  return s.length <= 3 ? s.toUpperCase() : s.charAt(0).toUpperCase() + s.slice(1)
}

export function toLayers(packs: PackEntry[]): Layer[] {
  return packs
    .map((p): Layer => {
      const short = p.name.replace(/^(org|user)\//, '')
      const label = p.scope === 'user' ? 'You' : p.scope === 'platform' ? 'Poseidon' : title(short)
      const secretKey = p.scope === 'user' ? 'user' : p.scope === 'org' ? 'org' : ''
      return { slug: layerSlug(p.name), pack: p, kind: p.scope, label, secretKey }
    })
    .sort((a, b) => ORDER.indexOf(a.kind) - ORDER.indexOf(b.kind))
}

// precedence says, in one line, which loaded layers this one beats and loses to on a clash.
export function precedence(l: Layer, all: Layer[]): string {
  if (l.kind === 'platform') return 'Nothing replaces its skills.'
  const rank = (x: Layer) => ORDER.indexOf(x.kind)
  const names = (ls: Layer[]) => ls.map((o) => o.label).join(', ')
  const lower = all.filter((o) => o !== l && rank(o) > rank(l) && o.kind !== 'platform')
  const higher = all.filter((o) => o !== l && rank(o) < rank(l))
  const parts = [lower.length && `wins over ${names(lower)}`, higher.length && `loses to ${names(higher)}`].filter(Boolean)
  return parts.length ? `On a clash it ${parts.join(' and ')}.` : 'Nothing else clashes with it.'
}
