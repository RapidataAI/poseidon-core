import { useSearchParams } from 'react-router-dom'
import { useAgentProfiles } from '@/api/hooks'
import type { AgentProfile, SecretEntry } from '@/api/types'
import type { Layer } from '@/lib/layers'

// useWithProfile keeps the picked profile on a Settings link, or drops it for Default.
export function useWithProfile() {
  const [params] = useSearchParams()
  return (path: string, profile: string | null = params.get('profile')) => (profile ? `${path}?profile=${encodeURIComponent(profile)}` : path)
}

// The profile Settings looks at the layers through: ?profile=<name>, else none (your own chats).
export function useProfileLens(): AgentProfile | undefined {
  const [params] = useSearchParams()
  const name = params.get('profile')
  const profiles = useAgentProfiles().data?.profiles
  return name ? profiles?.find((p) => p.name === name) : undefined
}

export type Take = 'gets' | 'skips' | 'locked'

export interface TakeRow {
  name: string
  description?: string
  take: Take
  why?: string
}

// What a session on the profile takes from one layer; without a profile, what your own chats take.
export function takes(layer: Layer, profile: AgentProfile | undefined, secrets: SecretEntry[]) {
  const ownSecrets = secrets.filter((s) => s.layer === layer.secretKey && s.target !== 'run')
  if (!profile) {
    return {
      skills: layer.pack.skills.map((s): TakeRow => ({ name: s.name, description: s.description, take: !s.overriddenBy && !s.ignoredFor ? 'gets' : 'skips' })),
      rules: layer.pack.rules.map((r): TakeRow =>
        r.replacedBy ? { name: `rules/${r.name}.md`, take: 'skips', why: `replaced by ${r.replacedBy}` } : { name: `rules/${r.name}.md`, take: 'gets' },
      ),
      secrets: ownSecrets.map((s): TakeRow => ({ name: s.name, take: s.winning ? 'gets' : 'skips' })),
    }
  }
  const offered = new Set(profile.available.filter((a) => a.pack === layer.pack.name).map((a) => a.name))
  const listed = new Set(layer.pack.skills.map((s) => s.name))
  const extra = profile.available.filter((a) => a.pack === layer.pack.name && !listed.has(a.name))
  const skills = [...layer.pack.skills, ...extra]
  return {
    skills: skills.map((s): TakeRow => {
      if (!offered.has(s.name)) return { name: s.name, description: s.description, take: 'locked', why: layer.kind === 'user' ? 'never your own' : 'not offered to profiles' }
      return { name: s.name, description: s.description, take: profile.spec.skills.includes(s.name) ? 'gets' : 'skips' }
    }),
    rules: layer.pack.rules.map((r): TakeRow =>
      layer.kind === 'platform' ? { name: `rules/${r.name}.md`, take: 'gets' } : { name: `rules/${r.name}.md`, take: 'locked', why: "replaced by the profile's brief" },
    ),
    secrets: ownSecrets.map((s): TakeRow =>
      profile.allow.secrets.includes(s.name)
        ? { name: s.name, take: profile.spec.secrets.includes(s.name) && s.winning ? 'gets' : 'skips' }
        : { name: s.name, take: 'locked', why: `${profile.moduleTitle} doesn't allow it` },
    ),
  }
}
