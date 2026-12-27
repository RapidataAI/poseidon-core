import { NavLink, useLocation } from 'react-router-dom'
import { Bot, Check, ChevronsUpDown, Globe, MessageSquare } from 'lucide-react'
import { useAgentProfiles, usePacks, useSaveSettings } from '@/api/hooks'
import type { AgentProfile } from '@/api/types'
import { AgentProfilesPanel } from '@/components/AgentProfilesPanel'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Switch } from '@/components/ui/switch'
import { layerSlug, toLayers } from '@/lib/layers'
import { useProfileLens, useWithProfile } from '@/lib/profileLens'
import { cn } from '@/lib/utils'

export const SESSIONS = 'sessions'


const COMPACT_WINDOWS = [0, 200_000, 300_000, 400_000, 500_000, 600_000, 800_000, 1_000_000]

// ProfileRow heads the layers: its name opens the profile's page, its button switches profile.
export function ProfileRow({ railLink }: { railLink: (active: boolean) => string }) {
  const profile = useProfileLens()
  const profiles = useAgentProfiles().data?.profiles ?? []
  const { pathname } = useLocation()
  const href = useWithProfile()
  const Icon = profile ? Bot : MessageSquare
  const item = (name: string | null, label: string, sub: string, I: typeof Bot) => (
    <DropdownMenuItem key={name ?? 'default'} asChild>
      <NavLink to={href(pathname, name)} className="flex items-start gap-2">
        <I size={14} className="mt-0.5 flex-none" />
        <span className="min-w-0 flex-1">
          <span className="block">{label}</span>
          <span className="block type-meta text-text-muted">{sub}</span>
        </span>
        {(profile?.name ?? null) === name && <Check size={14} className="mt-0.5 flex-none text-primary" />}
      </NavLink>
    </DropdownMenuItem>
  )
  return (
    <div className="relative">
      <NavLink to={href(`/settings/${SESSIONS}`)} className={({ isActive }) => cn(railLink(isActive), 'pr-9', profile && 'text-primary')}>
        <Icon size={16} />
        <span className="min-w-0 truncate">{profile?.name ?? 'Default'}</span>
      </NavLink>
      {profiles.length > 0 && (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <button
              type="button"
              aria-label="Switch profile"
              className="absolute right-1 top-1/2 flex size-7 -translate-y-1/2 items-center justify-center rounded-md text-text-muted hover:bg-surface-hover hover:text-text-strong"
            >
              <ChevronsUpDown size={14} />
            </button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="w-[260px]">
            {item(null, 'Default', 'Your own chats', MessageSquare)}
            <DropdownMenuSeparator />
            <DropdownMenuLabel>Started by modules</DropdownMenuLabel>
            {profiles.map((p) => item(p.name, p.name, p.moduleTitle, Bot))}
          </DropdownMenuContent>
        </DropdownMenu>
      )}
    </div>
  )
}

// ProfileHeader opens the profile's page: what it is, where it is defined and what bounds it.
export function ProfileHeader({ profile }: { profile?: AgentProfile }) {
  const packs = usePacks().data?.packs ?? []
  if (!profile)
    return (
      <div className="mb-8">
        <div className="flex items-center gap-2">
          <MessageSquare size={18} className="text-primary" />
          <h2 className="type-title text-text-strong">Default</h2>
        </div>
        <p className="mt-1 type-body text-text-muted">
          Your own chats. They take everything from the layers you load, plus your memory and every MCP server you connected. Switch the profile above the
          layers to see what a module's sessions take instead.
        </p>
      </div>
    )
  const home = toLayers(packs).find((l) => l.pack.name === profile.pack)
  return (
    <div className="mb-8">
      <div className="flex flex-wrap items-center gap-2">
        <Bot size={18} className="text-primary" />
        <h2 className="type-title text-text-strong">{profile.name}</h2>
        {profile.web && (
          <span className="flex items-center gap-1 type-meta text-text-muted">
            <Globe size={12} /> web
          </span>
        )}
      </div>
      <p className="mt-1 type-body text-text-muted">
        A session {profile.moduleTitle} starts on its own for one person: on their own agent login, with their secrets cut to the ones named here, and
        never their memory.
      </p>
      <dl className="mt-4 grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 rounded-lg border border-border-hairline p-3 type-ui">
        <dt className="text-text-muted">Defined in</dt>
        <dd className="text-text-body">
          <NavLink to={`/settings/${layerSlug(profile.pack)}?profile=${encodeURIComponent(profile.name)}`} className="text-primary hover:underline">
            {home?.label ?? profile.pack}
          </NavLink>
          {' · one definition for everyone; its members and admins change it'}
        </dd>
        <dt className="text-text-muted">Module allows</dt>
        <dd className="text-text-body">
          {[profile.web ? 'the web' : 'no web', profile.allow.secrets.length ? profile.allow.secrets.join(', ') : 'no secrets', profile.allow.mcp.length ? profile.allow.mcp.join(', ') : 'no MCP servers'].join(' · ')}
        </dd>
      </dl>
      <div className="mt-6">
        <AgentProfilesPanel name={profile.name} />
      </div>
    </div>
  )
}

// SessionDefaultsPanel is how every chat of yours behaves, pinned into each new session.
export function SessionDefaultsPanel() {
  const { data } = usePacks()
  const save = useSaveSettings()
  if (!data) return <p className="type-body text-text-muted">Loading…</p>
  const s = data.settings
  return (
    <div className="flex flex-col gap-3 rounded-lg border border-border-hairline p-3">
      <label className="flex items-center justify-between gap-3 type-ui text-text-body">
        Output style
        <select
          className="rounded-md border border-border-hairline bg-surface-card px-2 py-1 type-ui"
          value={s.outputStyle}
          disabled={save.isPending}
          onChange={(e) => save.mutate({ ...s, outputStyle: e.target.value })}
        >
          {data.outputStyles.map((o) => (
            <option key={o} value={o}>
              {o || 'Default'}
            </option>
          ))}
        </select>
      </label>
      <div className="flex items-center justify-between gap-3 type-ui text-text-body">
        Terminal notifications
        <Switch label="Terminal notifications" checked={s.notifyTerminal} onCheckedChange={(on) => !save.isPending && save.mutate({ ...s, notifyTerminal: on })} />
      </div>
      <div className="flex items-center justify-between gap-3 type-ui text-text-body">
        <span>
          Progress updates
          <span className="block type-meta text-text-muted">A short line every few tool calls, if the agent supports it</span>
        </span>
        <Switch label="Progress updates" checked={s.progressUpdates} onCheckedChange={(on) => !save.isPending && save.mutate({ ...s, progressUpdates: on })} />
      </div>
      <div className="flex items-center justify-between gap-3 type-ui text-text-body">
        Auto-compact
        <Switch
          label="Auto-compact"
          checked={!s.disableAutoCompact}
          onCheckedChange={(on) => !save.isPending && save.mutate({ ...s, disableAutoCompact: !on })}
        />
      </div>
      <label className={cn('flex items-center justify-between gap-3 type-ui text-text-body', s.disableAutoCompact && 'text-text-muted')}>
        <span>
          Compact at
          <span className="block type-meta text-text-muted">Never more than the model's context window</span>
        </span>
        <select
          className="rounded-md border border-border-hairline bg-surface-card px-2 py-1 type-ui"
          value={s.autoCompactWindow}
          disabled={save.isPending || s.disableAutoCompact}
          onChange={(e) => save.mutate({ ...s, autoCompactWindow: Number(e.target.value) })}
        >
          {COMPACT_WINDOWS.map((w) => (
            <option key={w} value={w}>
              {w === 0 ? "Model's full window" : w === 1_000_000 ? '1M tokens' : `${w / 1000}k tokens`}
            </option>
          ))}
        </select>
      </label>
    </div>
  )
}
