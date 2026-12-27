import { Link, useSearchParams } from 'react-router-dom'
import { Building2, Eye, Lock, Server, User, type LucideIcon } from 'lucide-react'
import { useSecrets } from '@/api/hooks'
import type { AgentProfile } from '@/api/types'
import { PageTabs, type TabPart } from '@/components/PageTabs'
import { PackFiles } from '@/components/PacksPanel'
import { SecretsPanel } from '@/components/SecretsPanel'
import { type Layer, type LayerKind, precedence } from '@/lib/layers'
import { takes, type TakeRow } from '@/lib/profileLens'
import { cn } from '@/lib/utils'
import { SlotBoundary } from '@/modules/SlotBoundary'
import type { SettingsBlock } from '@/modules/types'

export const LAYER_ICON: Record<LayerKind, LucideIcon> = { user: User, org: Building2, platform: Server }

const WHO: Record<LayerKind, string> = {
  user: 'Only you',
  org: 'Admins',
  platform: 'A pull request to Poseidon',
}

const ABOUT: Record<LayerKind, string> = {
  user: 'What only your sessions get, over the org.',
  org: 'What every session in the org gets.',
  platform: 'What Poseidon itself gives every session.',
}

// LayerPage is one layer: who owns it and what it adds; seen through a profile, what that profile takes.
// The blocks modules contribute to the layer are tabs beside its own.
export function LayerPage({
  layer,
  layers,
  profile,
  profileHref,
  blocks = [],
}: {
  layer: Layer
  layers: Layer[]
  profile?: AgentProfile
  profileHref: string
  blocks?: SettingsBlock[]
}) {
  const Icon = LAYER_ICON[layer.kind]
  return (
    <div>
      {profile && (
        <div className="mb-4 flex items-center gap-2 rounded-lg border border-border-hairline bg-surface-active/50 px-3 py-2 type-ui text-text-body">
          <Eye size={14} className="flex-none text-primary" />
          <span className="min-w-0 flex-1">
            Seen as <span className="font-medium text-text-strong">{profile.name}</span>: what its sessions take from this layer.
          </span>
          <Link to={profileHref} className="flex-none text-primary hover:underline">
            Edit the profile
          </Link>
        </div>
      )}
      <div className="flex flex-wrap items-start gap-3">
        <div className="flex size-10 flex-none items-center justify-center rounded-lg bg-surface-active text-primary">
          <Icon size={20} />
        </div>
        <div className="min-w-0 flex-1">
          <h2 className="type-title text-text-strong">{layer.label}</h2>
          <p className="mt-1 type-body text-text-muted">{ABOUT[layer.kind]}</p>
        </div>
      </div>
      <dl className="mt-4 grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 rounded-lg border border-border-hairline p-3 type-ui">
        <dt className="text-text-muted">Who changes it</dt>
        <dd className="text-text-body">{WHO[layer.kind]}</dd>
        <dt className="text-text-muted">Precedence</dt>
        <dd className="text-text-body">{precedence(layer, layers)}</dd>
        <dt className="text-text-muted">Takes effect</dt>
        <dd className="text-text-body">In new sessions, or a running one after a restart</dd>
      </dl>
      <div className="mt-6">
        <LayerTabs layer={layer} profile={profile} blocks={blocks} />
      </div>
    </div>
  )
}

function LayerTabs({ layer, profile, blocks }: { layer: Layer; profile?: AgentProfile; blocks: SettingsBlock[] }) {
  const secrets = useSecrets().data?.secrets ?? []
  const [params] = useSearchParams()
  const p = layer.pack
  let parts: TabPart[]
  if (profile) {
    const t = takes(layer, profile, secrets)
    const lens = (id: string, title: string, rows: TakeRow[], empty: string, mono?: boolean): TabPart => {
      const got = rows.filter((r) => r.take === 'gets').map((r) => r.name)
      return { id, title, count: `${got.length}/${rows.length}`, summary: got.join(', ') || 'takes none', body: <RowList rows={rows} empty={empty} mono={mono} /> }
    }
    parts = [lens('skills', 'Skills', t.skills, 'This layer has no skills.'), lens('rules', 'Rules', t.rules, 'This layer has no rules.')]
    if (layer.secretKey) parts.push(lens('secrets', 'Secrets', t.secrets, 'This layer sets no secrets.', true))
  } else {
    const own = [...new Set(secrets.filter((x) => x.layer === layer.secretKey).map((x) => x.name))]
    parts = [
      {
        id: 'skills',
        title: 'Skills and rules',
        count: String(p.skills.length + p.rules.length),
        summary: [...p.skills, ...p.rules].map((x) => x.name).join(', ') || 'empty',
        body: <PackFiles pack={p} />,
      },
    ]
    if (layer.secretKey) parts.push({ id: 'secrets', title: 'Secrets', count: String(own.length), summary: own.join(', ') || 'none', body: <SecretsPanel layer={layer.secretKey} /> })
    for (const b of blocks)
      parts.push({
        id: b.id,
        title: b.title,
        blurb: b.blurb,
        body: (
          <SlotBoundary moduleId={b.id} slot="SettingsPanel" resetKey={layer.slug}>
            <b.Panel />
          </SlotBoundary>
        ),
      })
  }
  const linked = params.has('secret') ? 'secrets' : params.has('history') ? 'skills' : undefined
  return <PageTabs parts={parts} label={layer.label} fallback={linked} />
}

function RowList({ rows, empty, mono }: { rows: TakeRow[]; empty: string; mono?: boolean }) {
  return (
    <>
      {rows.length === 0 ? (
        <p className="rounded-lg border border-dashed border-border-hairline p-3 type-body text-text-muted">{empty}</p>
      ) : (
        <div className="divide-y divide-border-hairline rounded-lg border border-border-hairline">
          {rows.map((r) => (
            <div key={r.name} className={cn('flex items-center gap-3 px-3 py-2', r.take !== 'gets' && 'opacity-70')}>
              <div className="min-w-0 flex-1">
                <div className={cn(mono ? 'type-code' : 'type-ui', 'text-text-strong')}>{r.name}</div>
                {r.description && <div className="truncate type-meta text-text-muted">{r.description}</div>}
              </div>
              {r.take === 'locked' ? (
                <span className="flex flex-none items-center gap-1 type-meta text-text-muted">
                  <Lock size={12} /> {r.why}
                </span>
              ) : (
                <span className={cn('flex-none type-meta', r.take === 'gets' ? 'text-primary' : 'text-text-muted')}>{r.take === 'gets' ? 'takes it' : 'not taken'}</span>
              )}
            </div>
          ))}
        </div>
      )}
    </>
  )
}
