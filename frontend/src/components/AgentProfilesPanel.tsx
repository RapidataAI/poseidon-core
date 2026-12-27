import { useState } from 'react'
import { Lock } from 'lucide-react'
import { ApiError } from '@/api/client'
import { useAgentProfiles, useSaveAgentProfile } from '@/api/hooks'
import type { AgentProfile, AgentProfileSpec, AgentProfilesResponse } from '@/api/types'
import { PageTabs, type TabPart } from '@/components/PageTabs'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'

const EFFORTS = ['', 'low', 'medium', 'high', 'xhigh', 'max']
const WEB_TOOLS = ['WebFetch', 'WebSearch']

// AgentProfilesPanel: one session profile a module starts under. A module's code sets what a profile
// may ever have (web, allowed MCP and secrets); its pack holds what people choose inside that.
export function AgentProfilesPanel({ name }: { name: string }) {
  const { data, error, isLoading } = useAgentProfiles()
  const p = data?.profiles.find((x) => x.name === name)

  if (isLoading) return <p className="type-body text-text-muted">Loading profile…</p>
  if (error || !data) return <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">Could not load profiles.</p>
  if (!p) return <p className="rounded-lg border border-border-hairline p-4 type-body text-text-muted">No running module declares {name}.</p>
  return <ProfileEditor key={`${p.name}@${p.rev}`} profile={p} models={data.models} tools={data.tools} catalog={data.catalog} />
}

// ProfileEditor edits what the pack holds; the module's ceiling shows locked.
function ProfileEditor({
  profile: p,
  models,
  tools,
  catalog,
}: {
  profile: AgentProfile
  models: string[]
  tools: string[]
  catalog: AgentProfilesResponse['catalog']
}) {
  const save = useSaveAgentProfile()
  const [spec, setSpec] = useState<AgentProfileSpec>(p.spec)
  const [agents, setAgents] = useState(p.agents)
  const [err, setErr] = useState<string | null>(null)
  const dirty = JSON.stringify(spec) !== JSON.stringify(p.spec) || agents !== p.agents
  const toggle = (key: 'skills' | 'mcp' | 'secrets' | 'deny', v: string, on: boolean) =>
    setSpec((s) => ({ ...s, [key]: on ? [...s[key], v].sort() : s[key].filter((x) => x !== v) }))
  const byPack = p.available.reduce<Record<string, AgentProfile['available']>>((acc, s) => {
    ;(acc[s.pack] ??= []).push(s)
    return acc
  }, {})

  const blocked = tools.filter((t) => (!p.web && WEB_TOOLS.includes(t)) || spec.deny.includes(t))
  const grants = [...spec.mcp, ...spec.secrets]
  const parts: TabPart[] = [
    {
      id: 'model',
      title: 'Model',
      summary: `${spec.model || "Owner's default"} · ${spec.effort || 'default effort'}`,
      body: (
        <div className="flex flex-wrap items-center gap-2">
          <select
            className="rounded-md border border-border-hairline bg-surface-base px-2 py-1 type-ui"
            value={spec.model}
            disabled={!p.canEdit}
            onChange={(e) => setSpec({ ...spec, model: e.target.value })}
          >
            <option value="">Owner's default</option>
            {[...new Set([...models, p.spec.model].filter(Boolean))].map((m) => (
              <option key={m} value={m}>
                {m}
              </option>
            ))}
          </select>
          <div className="flex flex-wrap overflow-hidden rounded-md border border-border-hairline">
            {EFFORTS.map((e) => (
              <button
                key={e || 'default'}
                type="button"
                disabled={!p.canEdit}
                onClick={() => setSpec({ ...spec, effort: e })}
                className={`px-2 py-1 type-ui ${spec.effort === e ? 'bg-surface-inset text-text-strong' : 'text-text-muted'}`}
              >
                {e || 'default'}
              </button>
            ))}
          </div>
        </div>
      ),
    },
    {
      id: 'skills',
      title: 'Skills',
      blurb: 'What the session can open, from the platform and org packs.',
      count: `${spec.skills.length}/${p.available.length}`,
      summary: spec.skills.join(', ') || 'none',
      body: (
        <>
          {Object.entries(byPack).map(([pack, skills]) => (
            <div key={pack} className="flex flex-col">
              <span className="type-label text-text-muted">{pack}</span>
              {skills.map((s) => (
                <Toggle
                  key={s.name}
                  label={s.name}
                  hint={s.description}
                  on={spec.skills.includes(s.name)}
                  disabled={!p.canEdit}
                  onChange={(on) => toggle('skills', s.name, on)}
                />
              ))}
            </div>
          ))}
        </>
      ),
    },
    {
      id: 'access',
      title: 'Access',
      blurb: `Nothing comes with a skill: the session gets only what is switched on here, inside what ${p.moduleTitle}'s code allows.`,
      count: String(grants.length),
      summary: [p.web ? 'web' : 'no web', ...(grants.length ? grants : ['no MCP servers or secrets'])].join(' · '),
      body: (
        <>
          <Locked
            label={p.web ? 'Web: on' : 'Web: off'}
            hint={p.web ? 'Reads the open web, so it gets private data only where allowed below.' : 'Reaches only the gateway and its model provider.'}
          />
          <Grants kind="MCP" names={catalog.mcp} allowed={p.allow.mcp} chosen={spec.mcp} module={p.moduleTitle} canEdit={p.canEdit} onChange={(n, on) => toggle('mcp', n, on)} />
          <Grants kind="Secret" names={catalog.secrets} allowed={p.allow.secrets} chosen={spec.secrets} module={p.moduleTitle} canEdit={p.canEdit} onChange={(n, on) => toggle('secrets', n, on)} />
        </>
      ),
    },
    {
      id: 'tools',
      title: 'Blocked tools',
      count: String(blocked.length),
      summary: blocked.join(', ') || 'none',
      body: (
        <div className="flex flex-wrap gap-1.5">
          {tools.map((t) => {
            const forced = !p.web && WEB_TOOLS.includes(t)
            const on = forced || spec.deny.includes(t)
            return (
              <button
                key={t}
                type="button"
                disabled={forced || !p.canEdit}
                onClick={() => toggle('deny', t, !on)}
                className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 type-ui ${
                  on ? 'border-status-failed/40 bg-red-500/10 text-status-failed' : 'border-border-hairline text-text-muted'
                }`}
              >
                {forced && <Lock className="size-3" />}
                {t}
              </button>
            )
          })}
        </div>
      ),
    },
    {
      id: 'brief',
      title: 'Brief',
      blurb: "AGENTS.md: the rules the session works by. Its prompt carries only the run's facts.",
      summary: agents.split('\n').find((l) => l.trim() && !l.startsWith('#')) ?? 'empty',
      body: (
        <Textarea
          className="min-h-64 font-mono type-code"
          value={agents}
          disabled={!p.canEdit}
          onChange={(e) => setAgents(e.target.value)}
        />
      ),
    },
  ]

  return (
    <div className="flex flex-col">
      <PageTabs parts={parts} label="Profile" />
      <div className="sticky bottom-0 z-10 mt-6 border-t border-border-hairline bg-surface-app py-3">
        <div className="flex items-center justify-between gap-3">
          <span className="type-meta text-text-muted">
            {p.canEdit ? `Saves a revision of ${p.pack}; only people can change a profile.` : `Only an admin can change ${p.pack}.`}
          </span>
          {err && <span className="type-meta text-status-failed">{err}</span>}
          <Button
            size="sm"
            disabled={!dirty || save.isPending || !p.canEdit}
            onClick={() => {
              setErr(null)
              save.mutate(
                { name: p.name, baseRev: p.rev, spec, agents, message: `edit profile ${p.name}` },
                { onError: (e) => setErr(e instanceof ApiError ? e.message : 'Save failed.') },
              )
            }}
          >
            Save
          </Button>
        </div>
      </div>
    </div>
  )
}

function Toggle({ label, hint, on, disabled, onChange }: { label: string; hint?: string; on: boolean; disabled?: boolean; onChange: (on: boolean) => void }) {
  return (
    <label className="flex items-center justify-between gap-3 py-1">
      <span className="flex min-w-0 flex-col">
        <span className="type-ui text-text-body">{label}</span>
        {hint && <span className="truncate type-meta text-text-muted">{hint}</span>}
      </span>
      <Switch checked={on} label={label} onCheckedChange={(v) => !disabled && onChange(v)} />
    </label>
  )
}

function Locked({ label, hint }: { label: string; hint: string }) {
  return (
    <div className="flex items-center gap-2 py-1">
      <Lock className="size-3.5 text-text-muted" />
      <span className="flex flex-col">
        <span className="type-ui text-text-body">{label}</span>
        <span className="type-meta text-text-muted">{hint}</span>
      </span>
    </div>
  )
}

// Grants lists every name of one kind the viewer's own sessions get: the module's allowed ones as
// switches, the rest locked, so a missing grant reads as "not allowed" rather than "not there".
function Grants({
  kind,
  names,
  allowed,
  chosen,
  module,
  canEdit,
  onChange,
}: {
  kind: string
  names: string[]
  allowed: string[]
  chosen: string[]
  module: string
  canEdit: boolean
  onChange: (name: string, on: boolean) => void
}) {
  const all = [...new Set([...allowed, ...names])].sort()
  if (all.length === 0) return null
  return (
    <div className="flex flex-col">
      <span className="type-label text-text-muted">{kind === 'MCP' ? 'MCP servers' : 'Secrets'}</span>
      {all.map((n) =>
        allowed.includes(n) ? (
          <Toggle key={n} label={n} on={chosen.includes(n)} disabled={!canEdit} onChange={(on) => onChange(n, on)} />
        ) : (
          <Locked key={n} label={n} hint={`${module} doesn't allow it; that takes a reviewed change to the module.`} />
        ),
      )}
    </div>
  )
}
