import type { AccessBinding, AccessPermission, AccessPerson, AccessRole, AccessRule } from '../src/api/types.js'
import { iso } from './data.js'

type Role = AccessPermission['defaultRole']
type Extra = [name: string, title: string, role: Role, scoped?: boolean]

// [module id, module title, who opens it, its other permissions]: the size and shape of a real hub.
const MODULES: [string, string, Role, Extra[]][] = [
  ['claude', 'Claude', 'viewer', []],
  ['splits', 'Splits', 'member', []],
  ['threads', 'Threads', 'viewer', [['reply', 'Reply in a review thread', 'member']]],
  ['memory', 'Memory', 'member', [['edit-org', "Edit the org's shared memory", 'admin']]],
  ['transcripts', 'Transcripts', 'member', [['read-any', "Read anyone's transcripts", 'admin']]],
  ['dump', 'Dump', 'viewer', [['publish', 'Publish files on a public link', 'member', true]]],
  ['browser', 'Browser', 'member', []],
  ['mcp', 'MCP servers', 'member', [['manage-org', "Manage the org's MCP servers", 'admin']]],
  ['github', 'GitHub', 'viewer', [['merge', 'Merge a pull request from the dashboard', 'member', true]]],
  ['openrouter', 'OpenRouter', 'member', []],
  ['write-runs', 'Write runs', 'viewer', [
    ['use', 'Run scripts with a write-run capability', 'member', true],
    ['decide-any', "Decide and start anyone's runs", 'admin'],
  ]],
  ['rfcs', 'RFCs', 'viewer', [['decide', 'Accept or reject an RFC', 'member']]],
  ['apps', 'Apps', 'viewer', [['publish', 'Publish and roll back apps', 'member', true]]],
  ['experiments', 'Experiments', 'viewer', [['launch', 'Launch an A/B test', 'admin'], ['decide', 'Record a decision on an experiment', 'member']]],
  ['benchmarks', 'Benchmarks', 'viewer', [['edit', 'Edit benchmark cards', 'member']]],
  ['crm', 'CRM', 'member', [['crm.read', 'crm.read', 'member'], ['crm.write', 'crm.write', 'admin']]],
  ['whiteboards', 'Whiteboards', 'viewer', [['edit', 'Draw on whiteboards', 'member']]],
  ['papers', 'Papers', 'viewer', [['edit', 'Write and comment on papers', 'member']]],
  ['library', 'Library', 'viewer', [['edit', 'Write and delete notes', 'member']]],
  ['databases', 'Databases', 'member', [['query', 'Run queries on a database', 'member', true]]],
  ['releases', 'Releases', 'member', [['deploy', 'Queue a deploy', 'admin', true]]],
  ['rollouts', 'Rollouts', 'viewer', []],
  ['recordings', 'Recordings', 'viewer', [['delete', 'Delete recordings', 'admin']]],
  ['routines', 'Routines', 'member', [['manage-any', "Pause and edit anyone's routines", 'admin']]],
  ['android', 'Android devices', 'member', []],
]

const CORE: Extra[] = [
  ['spawn-vessel', 'Start chats and spawn vessels', 'member'],
  ['launch-work', 'Launch approved work', 'member'],
  ['assign', 'Reassign work', 'member'],
  ['approve-run', 'Approve write runs', 'member'],
  ['manage-shared-credentials', 'Manage the shared model key', 'admin'],
  ['manage-members', "See everyone's roles and manage members", 'admin'],
  ['manage-secrets', "Manage the org's secrets", 'admin'],
  ['manage-maintenance', 'Switch maintenance and work through it', 'admin'],
  ['manage-org-pack', 'Publish the org pack and decide proposals to it', 'admin'],
  ['manage-module-settings', "Change a module's settings", 'admin', true],
  ['open-any-chat', "Open, search and act on anyone's chats and inbox", 'admin'],
]

export const accessCatalog: AccessPermission[] = [
  ...CORE.map(([name, title, defaultRole, scoped]) => ({ permission: `core.${name}`, module: 'core', title, defaultRole, scoped: !!scoped })),
  ...MODULES.flatMap(([id, title, view, extras]) => [
    { permission: `${id}.view`, module: id, title: `Open ${title}`, defaultRole: view, scoped: false },
    ...extras.map(([name, t, defaultRole, scoped]) => ({
      permission: name.includes('.') ? name : `${id}.${name}`, module: id, title: t, defaultRole, scoped: !!scoped,
    })),
  ]),
]

// Restricted names a scoped permission's resources the built-in roles never reach.
const RESTRICTED: Record<string, string[]> = { 'write-runs.use': ['mongo-write'] }
const RANK: Record<Role, number> = { viewer: 0, member: 1, admin: 2 }

function builtinRules(role: Role): AccessRule[] {
  if (role === 'admin') return [{ permissions: ['*'] }]
  const reached = accessCatalog.filter((e) => RANK[role] >= RANK[e.defaultRole])
  const plain = reached.filter((e) => !RESTRICTED[e.permission]).map((e) => e.permission)
  const restricted = reached
    .filter((e) => RESTRICTED[e.permission])
    .map((e) => ({ permissions: [e.permission], resources: [`all but ${RESTRICTED[e.permission].join(', ')}`] }))
  return [...(plain.length ? [{ permissions: plain }] : []), ...restricted]
}

export const accessRoles: AccessRole[] = [
  ...(['admin', 'member', 'viewer'] as const).map((name) => ({ name, builtin: true, rules: builtinRules(name), ready: true, reason: 'Builtin' })),
  {
    name: 'data-ops',
    builtin: false,
    rules: [{ permissions: ['write-runs.use'], resources: ['mongo-write', 'pg-write'] }, { permissions: ['databases.*', 'crm.*'] }],
    ready: true,
    reason: 'Valid',
  },
  {
    name: 'support-readonly',
    builtin: false,
    rules: [{ permissions: ['crm.view', 'tickets.view', 'transcripts.view'] }],
    ready: false,
    reason: 'unknown_permission: spec.rules[0].permissions[1]: tickets.view names no permission of an enabled module',
  },
]

export const accessBindings: AccessBinding[] = [
  { name: 'data-ops', roleRef: 'data-ops', subjects: [{ kind: 'Group', name: 'data-ops' }, { kind: 'User', name: 'dana.whitfield@example.com' }], ready: true, reason: 'Valid' },
  { name: 'poseidon-admins', roleRef: 'admin', subjects: [{ kind: 'Group', name: 'poseidon-admins' }], ready: true, reason: 'Valid' },
  { name: 'poseidon-users', roleRef: 'member', subjects: [{ kind: 'Group', name: 'poseidon-users' }], ready: true, reason: 'Valid' },
  { name: 'support', roleRef: 'support-readonly', subjects: [{ kind: 'Group', name: 'support' }], ready: false, reason: 'role_not_found: spec.roleRef: no valid role support-readonly' },
]

type Grant = AccessPerson['roles'][number]
const viaGroup = (role: string, group: string): Grant => ({ role, source: 'binding', via: `group ${group}` })
const helmAdmin: Grant = { role: 'admin', source: 'helm', via: 'set in Helm' }
const USERS = ['poseidon-users']
const ADMINS = ['poseidon-admins', 'poseidon-users']

function person(email: string, groups: string[] | null, extra: Grant[] = [], syncedMinutesAgo = 40): AccessPerson {
  const synced = groups ?? []
  const grants = [
    ...extra,
    ...(synced.includes('data-ops') ? [viaGroup('data-ops', 'data-ops')] : []),
    ...(synced.includes('poseidon-admins') ? [viaGroup('admin', 'poseidon-admins')] : []),
    ...(synced.includes('poseidon-users') ? [viaGroup('member', 'poseidon-users')] : []),
  ]
  return {
    email,
    roles: grants,
    groups: synced,
    groupsAt: groups === null ? null : iso(syncedMinutesAgo),
  }
}

export const accessPeople: AccessPerson[] = [
  person('riley@example.com', USERS, [helmAdmin], 12),
  person('ada.lindqvist@example.com', USERS, [helmAdmin], 95),
  person('noor.haddad@example.com', USERS, [helmAdmin], 300),
  person('marco.bellini@example.com', ADMINS, [], 25),
  person('priya.raman@example.com', ADMINS, [], 60),
  person('jonas.keller@example.com', ADMINS, [], 180),
  person('sofia.alvarez@example.com', ADMINS, [], 1440),
  person('dana.whitfield@example.com', USERS, [{ role: 'data-ops', source: 'binding', via: 'user binding' }], 70),
  person('tomas.novak@example.com', ['poseidon-users', 'data-ops'], [], 33),
  person('lea.fischer@example.com', ['poseidon-users', 'data-ops'], [], 410),
  person('kenji.watanabe@example.com', USERS, [], 15),
  person('amara.okafor@example.com', USERS, [], 50),
  person('lukas.brandt@example.com', USERS, [], 220),
  person('elif.yilmaz@example.com', USERS, [], 900),
  person('oscar.lindgren@example.com', USERS, [], 2880),
  person('hannah.morris@example.com', USERS, [], 75),
  person('mateo.rossi@example.com', ['poseidon-users', 'support'], [], 130),
  person('ines.carvalho@example.com', USERS, [], 5),
  person('felix.wagner@example.com', USERS, [], 640),
  person('zara.ahmed@example.com', USERS, [], 4320),
  person('new.hire@example.com', null),
  person('contractor.bob@example.com', null),
]
