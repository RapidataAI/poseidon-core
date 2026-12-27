import { useAccessBindings, useAccessCatalog, useAccessPeople, useAccessRoles } from '@/api/hooks'
import type { AccessBinding, AccessPermission, AccessPerson, AccessRole } from '@/api/types'

export type Grant = AccessPerson['roles'][number]

export interface ModuleGroup {
  id: string
  title: string
  permissions: AccessPermission[]
}

// A role's reach on one permission: everywhere, only on some resources, or everywhere but some.
export interface Reach {
  resources?: string[]
  except?: string[]
}

export interface RoleModel {
  role: AccessRole
  grants: Map<string, Reach>
  bindings: AccessBinding[]
  holders: AccessPerson[]
}

export interface AccessModel {
  catalog: AccessPermission[]
  modules: ModuleGroup[]
  roles: RoleModel[]
  people: AccessPerson[]
  self: boolean
}

export const BUILTIN_ORDER = ['admin', 'member', 'viewer']

// useAccessModel joins the four Access reads into who holds what and what each role reaches.
export function useAccessModel() {
  const catalog = useAccessCatalog()
  const roles = useAccessRoles()
  const bindings = useAccessBindings()
  const people = useAccessPeople()
  const queries = [catalog, roles, bindings, people]
  const isLoading = queries.some((q) => q.isLoading)
  const error = queries.find((q) => q.error)?.error ?? null
  if (isLoading || error || !catalog.data || !roles.data || !bindings.data || !people.data) return { isLoading, error, model: null }
  return { isLoading, error, model: buildModel(catalog.data, roles.data, bindings.data, people.data, people.self) }
}

function buildModel(catalog: AccessPermission[], roles: AccessRole[], bindings: AccessBinding[], people: AccessPerson[], self: boolean): AccessModel {
  const ordered = [...roles].sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name))
  return {
    catalog,
    modules: groupModules(catalog),
    roles: ordered.map((role) => ({
      role,
      grants: reachOf(role, catalog),
      bindings: bindings.filter((b) => b.roleRef === role.name),
      holders: people.filter((p) => p.roles.some((g) => g.role === role.name)),
    })),
    people: [...people].sort((a, b) => topRank(a) - topRank(b) || a.email.localeCompare(b.email)),
    self,
  }
}

function rank(r: AccessRole): number {
  const i = BUILTIN_ORDER.indexOf(r.name)
  return i < 0 ? BUILTIN_ORDER.length : i
}

function topRank(p: AccessPerson): number {
  const ranks = p.roles.map((g) => BUILTIN_ORDER.indexOf(g.role)).filter((i) => i >= 0)
  return ranks.length ? Math.min(...ranks) : BUILTIN_ORDER.length
}

function groupModules(catalog: AccessPermission[]): ModuleGroup[] {
  const byId = new Map<string, AccessPermission[]>()
  for (const p of catalog) byId.set(p.module, [...(byId.get(p.module) ?? []), p])
  return [...byId.entries()].map(([id, permissions]) => ({ id, title: moduleTitle(id, permissions), permissions }))
}

function moduleTitle(id: string, permissions: AccessPermission[]): string {
  if (id === 'core') return 'Core'
  const view = permissions.find((p) => p.permission === `${id}.view`)
  return view?.title.replace(/^Open /, '') ?? id
}

const ALL_BUT = 'all but '

function reachOf(role: AccessRole, catalog: AccessPermission[]): Map<string, Reach> {
  const out = new Map<string, Reach>()
  if (!role.ready) return out
  for (const rule of role.rules) {
    for (const entry of rule.permissions) {
      for (const p of expand(entry, catalog)) {
        const only = rule.resources?.filter((r) => !r.startsWith(ALL_BUT))
        const except = rule.resources?.filter((r) => r.startsWith(ALL_BUT)).flatMap((r) => r.slice(ALL_BUT.length).split(', '))
        const cur = out.get(p)
        if (cur && !cur.resources && !cur.except) continue
        const next: Reach = only?.length ? { resources: [...(cur?.resources ?? []), ...only] } : except?.length ? { except } : {}
        out.set(p, next)
      }
    }
  }
  return out
}

function expand(entry: string, catalog: AccessPermission[]): string[] {
  if (entry === '*') return catalog.map((p) => p.permission)
  if (entry.endsWith('.*')) return catalog.filter((p) => p.permission.startsWith(entry.slice(0, -1))).map((p) => p.permission)
  return catalog.some((p) => p.permission === entry) ? [entry] : []
}

// rolesOf folds a person's grants into one entry per role, keeping every reason.
export function rolesOf(p: AccessPerson): { role: string; why: Grant[] }[] {
  const out: { role: string; why: Grant[] }[] = []
  for (const g of p.roles) {
    const cur = out.find((x) => x.role === g.role)
    if (cur) cur.why.push(g)
    else out.push({ role: g.role, why: [g] })
  }
  return out.sort((a, b) => orderOf(a.role) - orderOf(b.role))
}

function orderOf(role: string): number {
  const i = BUILTIN_ORDER.indexOf(role)
  return i < 0 ? BUILTIN_ORDER.length : i
}

// displayName turns ada.lindqvist@… into Ada Lindqvist, for avatars and headings.
export function displayName(email: string): string {
  return email
    .split('@')[0]
    .split(/[._-]+/)
    .filter(Boolean)
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1))
    .join(' ')
}

export function reachText(r: Reach | undefined): string {
  if (!r) return ''
  if (r.resources) return `only ${r.resources.join(', ')}`
  if (r.except) return `not ${r.except.join(', ')}`
  return ''
}

// reasonText turns "code: field: message" into the message a reader acts on.
export function reasonText(reason: string): string {
  const parts = reason.split(': ')
  return parts.length >= 3 ? parts.slice(2).join(': ') : reason || 'Not ready'
}

// sourceLabel names where a grant comes from, as a short chip.
export function sourceLabel(g: Grant): string {
  switch (g.source) {
    case 'binding':
      return g.via === 'user binding' ? 'Named directly' : g.via.replace(/^group /, 'Group ')
    case 'helm':
      return 'Helm'
  }
  return g.via
}

export interface GroupModel {
  name: string
  roles: { role: string; binding: AccessBinding }[]
  members: AccessPerson[]
}

// groupsOf is every identity group a binding names, with the signed-in people synced into it.
export function groupsOf(model: AccessModel): GroupModel[] {
  const out = new Map<string, GroupModel>()
  for (const r of model.roles) {
    for (const b of r.bindings) {
      for (const s of b.subjects) {
        if (s.kind !== 'Group') continue
        const g = out.get(s.name) ?? { name: s.name, roles: [], members: model.people.filter((p) => p.groupsAt && p.groups.includes(s.name)) }
        g.roles.push({ role: r.role.name, binding: b })
        out.set(s.name, g)
      }
    }
  }
  return [...out.values()].sort((a, b) => orderOf(a.roles[0].role) - orderOf(b.roles[0].role) || a.name.localeCompare(b.name))
}

// splitOpenOnly separates modules whose only permission is opening them, so a list can fold them into one line.
export function splitOpenOnly(modules: ModuleGroup[]): { full: ModuleGroup[]; openOnly: ModuleGroup[] } {
  const openOnly = modules.filter((m) => m.permissions.length === 1 && m.permissions[0].permission === `${m.id}.view`)
  return { full: modules.filter((m) => !openOnly.includes(m)), openOnly }
}

export function roleSummary(r: RoleModel, model: AccessModel): string {
  if (r.role.name === 'admin') return 'Everything'
  if (!r.role.ready) return 'Grants nothing'
  return `${r.grants.size} of ${model.catalog.length} permissions`
}
