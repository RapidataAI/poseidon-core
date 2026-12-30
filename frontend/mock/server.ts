// A stateful, in-memory mock of the Poseidon gateway API, wired into Vite's dev
// server as middleware. Run with `npm run dev:mock` (sets MOCK=1). It serves
// every /api/* endpoint the dashboard calls — sessions, chats, messages,
// credentials — backed by ./data.ts and mutated as you click,
// so you can iterate on the UI with no gateway, Postgres, or Kubernetes.
//
// State lives for the lifetime of the dev server; restart (or edit data.ts) to
// reset. This is intentionally simple — enough to exercise the UI, not a
// faithful reimplementation of the gateway's semantics.

import type { Plugin, Connect, HtmlTagDescriptor, PreviewServer, ViteDevServer } from 'vite'
import type { ServerResponse } from 'node:http'
import { existsSync, readdirSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Chat, ChatLiveState, Session, Activity, Login, ToolEvent, ToolEventDetail, ModuleSetting, ModuleSettings } from '../src/api/types.js'
import { findPackageRoot } from '../vite-plugin.js'

// The inbox mixes several row kinds behind one list; they share this envelope.
export interface InboxItem {
  kind: string
  title?: string
  vessel?: string
  runId?: number
  sessionKey?: string
  chatId?: string
  pack?: string
  rev?: number
  reason?: string
  updatedAt?: string
  repo?: string
  number?: number
  url?: string
  author?: string
}
import { accessBindings, accessCatalog, accessPeople, accessRoles } from './access.js'
import { seed, iso, type Loose, type MockSession, type MockState } from './data.js'
import { placeSidebar } from '../src/test/sidebar.js'
import { gatewayModules, runtimeConfigScript } from './runtimeConfig.js'

const mockPacks = {
  catalog: [
    { name: 'platform', scope: 'platform', skills: [{ name: 'share-files', description: 'Use for host this.', path: 'skills/share-files/SKILL.md' }, { name: 'expose-dev-stack', description: 'Use for give me a link to the running app.', path: 'skills/expose-dev-stack/SKILL.md' }], rules: [{ name: 'rules', scoped: false, path: 'rules/rules.md' }, { name: 'environment', scoped: false, path: 'rules/environment.md', replacedBy: 'org/example' }], required: true, readOnly: true },
    { name: 'user/riley', scope: 'user', skills: [] as { name: string; description: string; path: string }[], rules: [], required: true },
    { name: 'org/example', scope: 'org', skills: [{ name: 'release-notes', description: 'Use for write the release notes.', path: 'skills/release-notes/SKILL.md' }, { name: 'run-migrations', description: 'Use for run the database migrations.', path: 'skills/run-migrations/SKILL.md' }, { name: 'triage-alerts', description: 'Use for why did this alert fire.', path: 'skills/triage-alerts/SKILL.md' }, { name: 'deploy-preview', description: 'Use for deploy preview.', path: 'skills/deploy-preview/SKILL.md' }, { name: 'media-api', description: 'Use for media api.', path: 'skills/media-api/SKILL.md' }, { name: 'metrics-report', description: 'Use for metrics report.', path: 'skills/metrics-report/SKILL.md' }], rules: [{ name: 'rules', scoped: false, path: 'rules/rules.md' }, { name: 'example-api', scoped: true, path: 'rules/example-api.md' }], required: true },
  ],
  settings: { outputStyle: 'concise', notifyTerminal: true, disableAutoCompact: false, autoCompactWindow: 0, progressUpdates: false },
}

const mockModuleSettings = [
  {
    id: 'apps', title: 'Apps',
    settings: [
      { key: 'POSEIDON_APPS_MAX_APPS_PER_USER', label: 'Apps per person', help: 'How many apps one person may have. 0 allows none.', kind: 'int', min: '0', default: '5', value: '8', source: 'saved', saved: { value: '8', by: 'riley@example.com', at: iso(60 * 24 * 3) } },
      { key: 'POSEIDON_APPS_MAX_DISK_GI_PER_USER', label: 'Disk per person', help: 'In GiB, over all of their apps.', kind: 'int', min: '0', default: '50', value: '50', source: 'default' },
      { key: 'POSEIDON_APPS_IDLE_MINUTES', label: 'Idle minutes', help: 'How long a new app runs without a visit before it sleeps. Existing apps keep theirs.', kind: 'int', min: '10', max: '1440', default: '30', value: '30', source: 'default' },
    ],
  },
  {
    id: 'model-watch', title: 'Model watch',
    settings: [
      { key: 'POSEIDON_MODEL_WATCH_INTERVAL', label: 'Check every', help: 'How often the sources are read for new models.', kind: 'duration', min: '1m', default: '15m', value: '15m', source: 'default', saved: { value: '30s', invalid: 'must be at least 1 minute', by: 'ada@example.com', at: iso(60 * 5) } },
      { key: 'POSEIDON_MODEL_WATCH_RECIPIENTS', label: 'Recipients', help: 'People who get each new model as a direct message.', kind: 'list', default: '', value: 'riley@example.com,sam@example.com', source: 'saved', saved: { value: 'riley@example.com,sam@example.com', by: 'riley@example.com', at: iso(60 * 26) } },
      { key: 'POSEIDON_MODEL_WATCH_SPACES', label: 'Chat spaces', help: 'Spaces that get each new model. A space must also be on the Chat post list.', kind: 'list', default: '', value: 'Models,Frontend Dev', source: 'helm' },
      { key: 'POSEIDON_MODEL_WATCH_HF_ORGS', label: 'Hugging Face organizations', help: 'What a newly added one already published is not announced.', kind: 'list', default: 'black-forest-labs,stabilityai,Qwen', value: 'black-forest-labs,stabilityai,Qwen', source: 'default' },
      { key: 'POSEIDON_MODEL_WATCH_TRIAGE_ENABLED', label: 'Triage', help: 'A session looks at each new model first and drops what is not worth a message.', kind: 'bool', default: 'true', value: 'true', source: 'default' },
      { key: 'POSEIDON_MODEL_WATCH_X_INTERVAL', label: 'Search X every', help: 'Each search is billed.', kind: 'duration', min: '1h', default: '6h', value: '12h', source: 'helm', saved: { value: '4h', by: 'riley@example.com', at: iso(30) } },
      { key: 'POSEIDON_MODEL_WATCH_X_HANDLES', label: 'X accounts', kind: 'list', max: '20', default: '', value: '', source: 'default' },
    ],
  },
  {
    id: 'paper-watch', title: 'Paper watch',
    settings: [
      { key: 'POSEIDON_PAPER_WATCH_INTERVAL', label: 'Check every', help: 'How often new papers are searched.', kind: 'duration', min: '1h', default: '12h', value: '12h', source: 'default' },
      { key: 'POSEIDON_PAPER_WATCH_RECIPIENTS', label: 'Recipients', help: 'People who get each new paper as a direct message.', kind: 'list', default: '', value: '', source: 'default' },
      { key: 'POSEIDON_PAPER_WATCH_SPACES', label: 'Chat spaces', help: 'Spaces that get each new paper. A space must also be on the Chat post list.', kind: 'list', default: '', value: 'Research', source: 'helm' },
      { key: 'POSEIDON_PAPER_WATCH_TRIAGE_ENABLED', label: 'Triage', help: 'A session reads each new paper first and drops what is not worth a message.', kind: 'bool', default: 'true', value: 'true', source: 'default' },
    ],
  },
] as ModuleSettings[]

// problemOf stands in for the gateway's parser, for the bounds the mock's settings have.
function problemOf(s: ModuleSetting, text: string): string | undefined {
  const minutes = (t: string) => { const m = /^(\d+)(s|m|h)$/.exec(t.trim()); return m ? Number(m[1]) * { s: 1 / 60, m: 1, h: 60 }[m[2] as 's' | 'm' | 'h'] : NaN }
  if (s.kind === 'list') return s.max && text.split(',').filter((x) => x.trim()).length > Number(s.max) ? `Must have at most ${s.max} entries.` : undefined
  if (s.kind !== 'int' && s.kind !== 'duration') return undefined
  const num = s.kind === 'int' ? (t: string) => (/^-?\d+$/.test(t.trim()) ? Number(t) : NaN) : minutes
  if (Number.isNaN(num(text))) return s.kind === 'int' ? 'Must be a whole number.' : 'Must be a duration like 30m or 4h.'
  const words = (t: string) => t.replace(/^1m$/, '1 minute').replace(/^1h$/, '1 hour')
  if (s.min && num(text) < num(s.min)) return `Must be at least ${words(s.min)}.`
  if (s.max && num(text) > num(s.max)) return `Must be at most ${words(s.max)}.`
  return undefined
}

const profileSkills = [
  { name: 'add-mcp-server', pack: 'platform', description: 'Add a custom MCP server — command, API key or OAuth.' },
  { name: 'daily-recap', pack: 'platform', description: "Summarise the user's own recent Poseidon sessions." },
  { name: 'decompose-feature', pack: 'platform', description: 'Split work into child vessels.' },
  { name: 'expose-dev-stack', pack: 'platform', description: 'Serve one process from your vessel on a public subdomain.' },
  { name: 'manage-packs', pack: 'platform', description: 'Publish skills and rules into the org pack or your own.' },
  { name: 'manage-secrets', pack: 'platform', description: 'Save a key or connection string as an env var.' },
  { name: 'project-manager', pack: 'platform', description: 'Design and decompose a multi-repo feature.' },
  { name: 'request-write-run', pack: 'platform', description: 'Get a one-shot ops script executed.' },
  { name: 'share-files', pack: 'platform', description: 'Upload an artifact and get a URL that outlives this session.' },
  { name: 'browser-automation', pack: 'platform', description: 'Drive a real headless browser where curl returns an empty SPA shell.' },
  { name: 'release-notes', pack: 'org/example', description: 'Write the release notes from merged pull requests.' },
  { name: 'run-migrations', pack: 'org/example', description: 'Run the database migrations against a preview.' },
  { name: 'metrics-report', pack: 'org/example', description: 'Query the metrics reporting API.' },
]
const mockProfiles = {
  models: ['opus', 'sonnet', 'haiku'],
  catalog: { mcp: ['github', 'linear', 'filesystem', 'playwright', 'sentry'], secrets: ['METRICS_API_KEY', 'DATABASE_URL', 'SENTRY_API_KEY', 'SERP_API_KEY'] },
  tools: ['Bash', 'Edit', 'Write', 'WebFetch', 'WebSearch', 'Task'],
  profiles: [
    { name: 'example-research', module: 'example', moduleTitle: 'Example', pack: 'org/example', rev: 1, web: true,
      allow: { mcp: [] as string[], secrets: [] as string[] },
      spec: { skills: ['share-files'], mcp: [] as string[], secrets: [] as string[], model: 'opus', effort: 'high', deny: [] as string[] },
      agents: '# example-research\n', canEdit: true, available: profileSkills,
      updatedBy: 'riley@example.com', updatedAt: '2026-10-23T13:12:00Z' },
    { name: 'example-triage', module: 'example', moduleTitle: 'Example', pack: 'org/example', rev: 2, web: false,
      allow: { mcp: ['linear'], secrets: ['SERP_API_KEY'] },
      spec: { skills: ['browser-automation'], mcp: [] as string[], secrets: [] as string[], model: 'claude-haiku-5-5', effort: 'low', deny: [] as string[] },
      agents: '# example-triage\n', canEdit: true, available: profileSkills,
      updatedBy: 'poseidon', updatedAt: '2026-10-23T14:40:00Z' },
  ],
}

// Settings › What sessions get and Settings → MCP servers: the layered env vars and the servers the viewer's packs ship.
const mockSecrets = {
  entries: [
    { name: 'METRICS_API_KEY', layer: 'org', hint: '••••a91c', source: 'managed', winning: true },
    { name: 'SENTRY_API_KEY', layer: 'org', hint: '••••3f9a', source: 'managed', winning: false },
    { name: 'SENTRY_API_KEY', layer: 'user', hint: '••••0d4e', source: 'settings', setBy: 'riley@example.com', setAt: '2026-10-08T09:12:00Z', winning: true },
    { name: 'DATABASE_URL', layer: 'org', hint: '••••e2b0', source: 'settings', setBy: 'jordan@example.com', setAt: '2026-10-07T16:40:00Z', winning: false },
    { name: 'HF_TOKEN', layer: 'user', hint: '••••r3ad', source: 'settings', setBy: 'riley@example.com', setAt: '2026-11-20T08:02:00Z', winning: true },
    { name: 'DATABASE_URL', layer: 'user', hint: '••••lo42', source: 'settings', setBy: 'riley@example.com', setAt: '2026-11-22T10:00:00Z', winning: true },
    { name: 'DATABASE_URL', layer: 'org', target: 'run', hint: '••••w8rt', source: 'settings', setBy: 'jordan@example.com', setAt: '2026-11-21T10:00:00Z', winning: true },
    { name: 'METRICS_API_KEY', layer: 'user', target: 'run', hint: '••••kz77', source: 'settings', setBy: 'riley@example.com', setAt: '2026-11-25T12:00:00Z', winning: true },
    { name: 'HF_TOKEN', layer: 'user', target: 'run', hint: '••••wr1t', source: 'settings', setBy: 'riley@example.com', setAt: '2026-11-26T09:30:00Z', winning: true },
  ].map((e) => ({ target: 'session', ...e })) as { name: string; layer: string; target: string; hint: string; source: string; setBy?: string; setAt?: string; winning: boolean }[],
  servers: [
    { id: 'filesystem', title: 'Filesystem', pack: 'org/example', auth: 'none', available: true, connected: false },
    { id: 'linear', title: 'Linear', pack: 'user/riley', auth: 'key', requires: [{ name: 'LINEAR_API_KEY', set: false }], available: true, connected: false },
    { id: 'playwright', title: 'playwright', pack: 'platform', auth: 'none', available: true, connected: false },
    { id: 'sentry', title: 'Sentry', pack: 'org/example', auth: 'key', requires: [{ name: 'SENTRY_API_KEY', set: true }], available: true, connected: false },
    { id: 'github', title: 'GitHub', pack: 'user/riley', auth: 'oauth', available: true, connected: true, connectedAt: '2026-10-08T10:20:00Z' },
    {
      id: 'gdrive', title: 'Google Drive', pack: 'org/example', auth: 'oauth', available: true, connected: true, connectedAt: '2026-11-02T08:00:00Z',
      lapse: { reason: 'refused', at: '2026-11-20T09:30:00Z', detail: '400 Bad Request: invalid_grant' },
    },
    { id: 'slack', title: 'Slack', pack: 'user/riley', auth: 'oauth', available: false, connected: false, error: 'https://slack.com has no dynamic registration and no client in gateway config' },
  ] as Record<string, unknown>[],
}

// Every src/modules directory with an index, which is what vite.config.ts compiles in (modules_test.go).
function compiledModules(): string[] {
  const dir = path.join(findPackageRoot(fileURLToPath(new URL('.', import.meta.url))), 'src', 'modules')
  return readdirSync(dir, { withFileTypes: true })
    .filter((e) => e.isDirectory() && ['index.ts', 'index.tsx'].some((f) => existsSync(path.join(dir, e.name, f))))
    .map((e) => e.name)
    .sort()
}

export const runtimeConfigPluginName = 'poseidon-runtime-config'
export const mockApiPluginName = 'poseidon-mock-api'
const gatewayConfigRoute = '/@poseidon/runtime-config.js'

// The runtime config the gateway would inject into index.html (Storybook's iframe.html too): the
// modules the given gateway runs, or every compiled-in one without its answer; ?modules= wins.
export function runtimeConfigPlugin(gateway?: string, extraIds: string[] = []): Plugin {
  return {
    name: runtimeConfigPluginName,
    configureServer: (server) => {
      if (!gateway) return
      server.middlewares.use(gatewayConfigRoute, (req, res) => {
        void gatewayModules(gateway, req.headers.cookie).then((ids) => {
          res.setHeader('Content-Type', 'text/javascript')
          res.setHeader('Cache-Control', 'no-store')
          res.end(runtimeConfigScript(ids ?? [...compiledModules(), ...extraIds]))
        })
      })
    },
    transformIndexHtml: (): HtmlTagDescriptor[] => [
      gateway
        ? { tag: 'script', attrs: { src: gatewayConfigRoute }, injectTo: 'body' }
        : { tag: 'script', children: runtimeConfigScript([...compiledModules(), ...extraIds]), injectTo: 'body' },
    ],
  }
}

// A deployment's own modules beside src/modules: their ids, plus the routes, nav badges and credential
// fields their mock.ts files serve. handle answers a path below /api, or passes it on with undefined.
export interface MockModules {
  ids: string[]
  handle?(req: MockRequest): MockReply | undefined
  navBadges?(viewer: string, list: (path: string) => Promise<Body[] | undefined>): Promise<Record<string, [count: number, highlight?: boolean]>>
  credentials?: Record<string, unknown>
  inbox?(viewer: string, mine: boolean): { bucket: string; kind: string; items: InboxItem[] }[]
  // Rows the deployment's modules add to one session's logins, after core's.
  logins?(session: string): Login[]
}
export interface MockRequest {
  path: string
  method: string
  body: Body
  url: URL
  viewer: string
  referer?: string
  nextSeq: () => number
}
export type MockReply =
  | [status: number, payload?: unknown, headers?: Record<string, string>]
  | { stream: string[] }
  | { body: string | Uint8Array; contentType: string; headers?: Record<string, string> }

export function mockApiPlugin(mods: MockModules = { ids: [] }): Plugin {
  const install = (server: ViteDevServer | PreviewServer) => {
    const state = seed()
    Object.assign(state.credentials, mods.credentials)
    // ?stale=<n> on the page names the build it is behind, so a snoozed banner returns under a new n.
    server.middlewares.use('/build-id', (req, res) => {
      const page = new URL(req.headers.referer ?? '/', 'http://mock')
      res.end(`mock${page.searchParams.get('stale') ?? ''}`)
    })
    server.middlewares.use('/api', (req, res, next) => {
      handle(req, res, state, mods).catch((err) => {
        console.error('[mock] error', err)
        json(res, 500, { error: 'mock_error', message: String(err) })
      })
      return undefined
      // next is intentionally unused: every /api path is owned by the mock.
      void next
    })
    server.config.logger.info('  \x1b[35m➜\x1b[0m  \x1b[1mmock API\x1b[0m: serving in-memory gateway (no cluster)')
  }
  return { name: mockApiPluginName, configureServer: install, configurePreviewServer: install }
}

// --- request plumbing ------------------------------------------------------

/**
 * Arbitrary client JSON. The mock reads fields off a body defensively
 * (`body?.field`) rather than validating it, so a precise type here would only
 * buy narrowing that no call site performs.
 */
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export type Body = any

// mockSharedPolicy is one deployment's shared-vessel policy, its keys spanning built-in, MCP and module settings.
const mockSharedPolicy = {
  capabilities: [
    { key: 'org-repo-pr', title: 'Org pull requests', description: 'Open draft PRs on organization repositories.' },
    { key: 'personal-repo-pr', title: 'Personal repo PRs', description: 'Open draft PRs on your personal repositories.' },
    { key: 'other-sessions', title: 'Other sessions', description: 'Read transcripts or metadata of your other sessions.' },
    { key: 'personal-secrets', title: 'Personal secrets', description: 'Expose your personal secrets to the session.' },
    { key: 'personal-packs', title: 'Personal packs', description: 'Mount your personal skills and rules packs.' },
  ],
  ceiling: {
    'org-repo-pr': true, 'write-runs': true, splits: true, message: true, 'personal-repo-pr': false,
    'dump-public': false, 'other-sessions': false, 'personal-memory': false, 'personal-secrets': false,
    'personal-packs': false, 'mcp:example': true, 'module:alpha.publish': true, 'module:alpha.secrets': true,
  } as Record<string, boolean>,
  defaults: { 'org-repo-pr': true, 'write-runs': true, splits: true } as Record<string, boolean>,
  overrides: {} as Record<string, boolean>,
  mcpServers: [{ id: 'example', title: 'Example Server' }],
  moduleCapabilities: [
    { key: 'write-runs', module: 'write-runs', title: 'Write-run proposals', description: 'Propose write runs (owner approval is always required).' },
    { key: 'splits', module: 'splits', title: 'Fleet splits', description: 'Propose child vessels (owner approval is always required).' },
    { key: 'message', module: 'splits', title: 'Cross-session messages', description: 'Send messages to parent, child, or peer sessions.' },
    { key: 'module:alpha.publish', module: 'alpha', title: 'Publish alpha items', description: 'Publish a new version of your alpha items.' },
    { key: 'module:alpha.secrets', module: 'alpha', title: 'Change alpha secrets', description: "Set or delete your alpha items' secrets." },
  ],
}

async function readBody(req: Connect.IncomingMessage): Promise<Body> {
  const chunks: Buffer[] = []
  for await (const c of req) chunks.push(c as Buffer)
  if (chunks.length === 0) return undefined
  const raw = Buffer.concat(chunks).toString('utf8')
  const ct = req.headers['content-type'] || ''
  if (ct.includes('application/json')) {
    try {
      return JSON.parse(raw)
    } catch {
      return undefined
    }
  }
  return raw // multipart (uploads) — we don't parse it, just acknowledge
}

const lessonFacts = { target: 'org', since: iso(3 * 24 * 60), holders: 2, helped: 0, off: 0, wrong: 0 }
const mockLessons = [
  { ...lessonFacts, id: 1, status: 'live', helped: 4, off: 1, trigger: 'samples? run .*--retry', body: 'A sample run that fails with `payment-required` is usually a rate limit, not an empty balance. Read `failure.output` before topping anything up: if it names a `limit`, wait for the reset and run it again.' },
  { ...lessonFacts, id: 2, status: 'live', target: 'repo:example-org/example-web', holders: 3, trigger: 'gh pr checks', body: 'A PR with conflicts runs no CI, so its checks look green when they never ran. Rebase first, then read the checks.' },
  { ...lessonFacts, id: 3, status: 'open', holders: 1, body: 'Price any new poller against the shared API budget before adding it.' },
  { ...lessonFacts, id: 4, status: 'retired', reason: 'agents that were shown it found it wrong', trigger: 'python3 -m venv', body: 'Virtual environments cannot be created in a session.' },
]

const mockMemory = {
  pack: 'memory/riley',
  share: true,
  rev: 4,
  files: [
    { path: 'MEMORY.md', body: '- [Ask with the picker](use-picker.md) — choices go through the picker, not prose' },
    { path: 'use-picker.md', body: 'When Riley has to pick between options, ask with the picker.' },
  ],
}

export function json(res: ServerResponse, status: number, body: unknown) {
  const text = body === undefined ? '' : JSON.stringify(body)
  res.statusCode = status
  res.setHeader('Content-Type', 'application/json')
  res.end(text)
}

export function noContent(res: ServerResponse) {
  res.statusCode = 204
  res.end()
}

// --- routing ---------------------------------------------------------------

async function handle(req: Connect.IncomingMessage, res: ServerResponse, st: MockState, mods: MockModules) {
  const url = new URL(req.url || '/', 'http://localhost')
  // The middleware is mounted at /api, so req.url is already stripped of it.
  const p = url.pathname.replace(/\/+$/, '') || '/'
  const seg = p.split('/').filter(Boolean) // e.g. ['sessions','ves-x','prompt']
  const m = req.method || 'GET'
  const body = m === 'GET' ? undefined : await readBody(req)

  // ---- dev switch: pretend the gateway is down ----
  // Visit /api/mock/outage?on=1 (or POST it) to flip; the composer's send queue
  // then has something to retry against. A GET with no ?on just reports.
  if (p === '/mock/outage') {
    const on = url.searchParams.get('on')
    if (on !== null) st.outage = on === '1' || on === 'true'
    else if (m === 'POST') st.outage = body?.on ?? !st.outage
    return json(res, 200, { outage: st.outage })
  }
  if (st.outage && seg[0] === 'sessions' && seg[2] === 'prompt') {
    return json(res, 503, { error: 'unavailable', message: 'mock gateway is down' })
  }

  // ---- logins: /api/mock/logins?count=1 lists only the Claude login on a session's details ----
  if (p === '/mock/logins') {
    st.mockLogins = Number(url.searchParams.get('count') || 3)
    return json(res, 200, { count: st.mockLogins })
  }

  // ---- maintenance: /api/mock/maintenance?on=1&admin=0 previews a non-admin's view ----
  if (p === '/mock/maintenance' || p === '/maintenance') {
    const cur = st.maintenance ?? { on: false, message: '', changedAt: iso(600) }
    if (p === '/mock/maintenance') {
      const on = url.searchParams.get('on')
      if (on !== null) st.maintenance = { ...cur, on: on === '1', changedBy: st.user.email, changedAt: new Date().toISOString() }
      const admin = url.searchParams.get('admin')
      if (admin !== null) st.maintenanceAdmin = admin !== '0'
    } else if (m === 'PUT') {
      st.maintenance = {
        on: !!body?.on,
        message: String(body?.message ?? ''),
        endsAt: body?.endsAt ?? undefined,
        changedBy: cur.on === !!body?.on ? cur.changedBy : st.user.email,
        changedAt: cur.on === !!body?.on ? cur.changedAt : new Date().toISOString(),
      }
    }
    const s = st.maintenance ?? cur
    const notice = (s.message || 'Poseidon is down for scheduled maintenance.') + (s.endsAt ? ` Expected back by ${new Date(s.endsAt).toUTCString()}.` : '')
    return json(res, 200, { ...s, notice, admin: st.maintenanceAdmin !== false })
  }

  // ---- an agent's pack proposal, as Settings history and its chat card read and settle it ----
  if (p.startsWith('/packs/user/riley/revisions/12')) {
    const prop = (st.packProposal ??= { state: 'proposed' })
    if (m === 'POST') Object.assign(prop, p.endsWith('/approve') ? { state: 'approved', appliedRev: 13 } : { state: 'rejected' }, { decidedBy: st.user.email })
    const revision = { pack: 'user/riley', rev: 12, parentRev: 11, authorEmail: st.user.email, authorKind: 'agent', vessel: 'ves-budget-cap',
      message: 'add Sentry MCP server', sha256: 'f00d', createdAt: iso(25), ...prop }
    if (m === 'POST') return json(res, 200, revision)
    const after = 'url: https://mcp.sentry.dev/mcp\nauth: oauth\n'
    return json(res, 200, { revision, canDecide: true, files: [{ path: 'mcp/sentry.yaml', status: 'added', after }] })
  }
  // An org pack proposal the viewer's agent made but only an admin may decide.
  if (p === '/packs/org/example/revisions/41') {
    const revision = { pack: 'org/example', rev: 41, parentRev: 40, state: 'proposed', authorEmail: st.user.email, authorKind: 'agent',
      vessel: 'ves-budget-cap', message: 'add release-notes skill', sha256: 'beef', createdAt: iso(1) }
    const after = '---\nname: release-notes\ndescription: Draft release notes from merged PRs.\n---\n'
    return json(res, 200, { revision, canDecide: false, files: [{ path: 'skills/release-notes/SKILL.md', status: 'added', after }] })
  }

  // Module mocks run ahead of core routes in dev/Storybook so out-of-tree /api/sessions/* and /api/chats/* routes are not caught by core 404/204 handlers.
  const mockReq: MockRequest = { path: p, method: m, body, url, viewer: st.user.email, referer: req.headers.referer, nextSeq: () => ++st.seq }
  const modReply = mods.handle?.(mockReq)
  if (modReply) return send(res, modReply)

  // ---- auth / user ----
  if (p === '/auth/user') return json(res, 200, st.user)
  if (p === '/users' && m === 'GET') return json(res, 200, { items: st.users })
  if (p === '/users/avatars') return json(res, 200, { items: [] })
  if (p === '/users/avatar') return noContent(res)

  // ---- personal memory (the memory module, Settings › You) ----
  if (p === '/memory' && m === 'GET') return json(res, 200, mockMemory)
  if (seg[0] === 'memory' && seg[1] === 'files' && (m === 'PUT' || m === 'DELETE')) {
    const path = seg.slice(2).join('/')
    mockMemory.files = mockMemory.files.filter((f) => f.path !== path)
    if (m === 'PUT') mockMemory.files.push({ path, body: String(body?.body ?? '') })
    mockMemory.rev++
    return json(res, 200, mockMemory)
  }

  if (p === '/memory/lessons') {
    if (m === 'PUT') mockMemory.share = Boolean(body?.share)
    return json(res, 200, { share: mockMemory.share })
  }
  if (p === '/memory/lessons/all' && m === 'GET') return json(res, 200, { canDismiss: true, canPromote: true, lessons: mockLessons })
  if (seg[0] === 'memory' && seg[1] === 'lessons' && seg.length === 4 && m === 'POST') {
    const lesson = mockLessons.find((l) => l.id === Number(seg[2]))
    if (lesson) lesson.status = seg[3] === 'promote' ? 'promoted' : 'dismissed'
    return json(res, 200, { id: Number(seg[2]), ...(seg[3] === 'promote' && { chatId: st.chats[0]?.id }) })
  }

  // ---- secrets + MCP servers (Settings › What sessions get, Settings → MCP servers) ----
  if (p === '/secrets' && m === 'GET') {
    return json(res, 200, { secrets: mockSecrets.entries, writable: ['user', 'org'] })
  }
  if (seg[0] === 'secrets' && seg.length >= 3) {
    const name = seg[seg.length - 1]
    const target = seg[1] === 'run' ? 'run' : 'session'
    const layer = seg.slice(target === 'run' ? 2 : 1, -1).join('/')
    const same = (e: { name: string; target: string }) => e.name === name && e.target === target
    mockSecrets.entries = mockSecrets.entries.filter((e) => !(same(e) && e.layer === layer))
    if (m === 'PUT') {
      const v = String(body?.value ?? '')
      if (layer === 'user') for (const e of mockSecrets.entries) if (same(e)) e.winning = false
      mockSecrets.entries.push({ name, layer, target, hint: v.length < 12 ? '••••' : '••••' + v.slice(-4), source: 'settings', setBy: st.user.email, setAt: new Date().toISOString(),
        winning: layer === 'user' || !mockSecrets.entries.some((e) => same(e) && e.layer === 'user') })
    } else {
      for (const e of mockSecrets.entries) if (same(e)) e.winning = true
    }
    return json(res, 200, { hint: '••••' })
  }
  if (p === '/connections' && m === 'GET') return json(res, 200, mockSecrets.servers)
  if (seg[0] === 'connections' && seg[2] === 'connect') {
    const row = mockSecrets.servers.find((x) => x.id === seg[1])
    if (row) Object.assign(row, { connected: true, connectedAt: new Date().toISOString(), lapse: undefined })
    res.statusCode = 302
    res.setHeader('Location', `/settings/mcp-servers?connection=${seg[1]}&outcome=connected`)
    return res.end()
  }
  if (seg[0] === 'connections' && seg.length === 2 && m === 'DELETE') {
    const row = mockSecrets.servers.find((x) => x.id === seg[1])
    if (row) Object.assign(row, { connected: false, connectedAt: undefined, lapse: undefined })
    return noContent(res)
  }
  if (seg[0] === 'packs' && seg[3] === 'files' && seg[4] === 'mcp' && m === 'PUT') {
    const id = (seg[5] ?? '').replace(/\.yaml$/, '')
    const y = String(body?.content ?? '')
    const oauth = /^auth: oauth$/m.test(y)
    const key = y.match(/^requires: \[(\w+)\]$/m)?.[1]
    mockSecrets.servers = mockSecrets.servers.filter((x) => x.id !== id)
    mockSecrets.servers.push({ id, title: y.match(/^title: "(.*)"$/m)?.[1] ?? id, pack: `${seg[1]}/${seg[2]}`,
      auth: oauth ? 'oauth' : key ? 'key' : 'none', requires: key ? [{ name: key, set: false }] : undefined, available: true, connected: false })
    mockSecrets.servers.sort((a, b) => String(a.id).localeCompare(String(b.id)))
    return json(res, 200, { rev: 2, state: 'live', sha256: 'mock' })
  }

  // ---- agent profiles (the profile row in Settings) ----
  if (p === '/agent-profiles' && m === 'GET') return json(res, 200, mockProfiles)
  if (seg[0] === 'agent-profiles' && seg.length === 2 && m === 'PUT') {
    const prof = mockProfiles.profiles.find((x) => x.name === seg[1])
    if (!prof) return json(res, 404, { error: 'not_found', message: 'no such profile' })
    if (body.baseRev !== prof.rev) return json(res, 409, { error: 'stale', message: 'someone saved this profile first' })
    Object.assign(prof, { spec: body.spec, agents: body.agents, rev: prof.rev + 1, updatedBy: st.user.email, updatedAt: iso(0) })
    return json(res, 200, { rev: prof.rev })
  }

  // ---- packs / profile / members (Settings › What sessions get, Settings → Members) ----
  if (p === '/machines' && m === 'GET') {
    return json(res, 200, [
      { name: 'standard', label: 'Standard', switchable: true },
      { name: 'highmem', label: 'High memory (104 GB)', switchable: true },
    ])
  }
  if (p === '/packs' && m === 'GET') {
    return json(res, 200, {
      packs: mockPacks.catalog.map((c) => ({ ...c, on: true, rev: 0 })),
      settings: mockPacks.settings,
      outputStyles: ['', 'concise'],
    })
  }
  if (seg[0] === 'packs' && seg[3] === 'skills' && seg[5] === 'move') return json(res, 200, { rev: 1, state: 'live', sha256: 'mock' })
  if (seg[0] === 'packs' && seg[3] === 'files' && m === 'GET') {
    const path = seg.slice(4).join('/')
    return json(res, 200, { path, content: `---\nname: ${seg[seg.length - 2]}\ndescription: mock\n---\n\n# ${path}\n\nMock body of ${seg[1]}/${seg[2]}/${path}.\n` })
  }
  if (seg[0] === 'packs' && (seg[3] === 'files' || seg[3] === 'revert')) return json(res, 200, { rev: 1, state: 'live', sha256: 'mock' })
  if (seg[0] === 'packs' && seg[3] === 'revisions' && seg[4]) {
    const before = '---\nname: demo\ndescription: mock\n---\n\nStep one.\nStep two.\n'
    return json(res, 200, {
      revision: { pack: `${seg[1]}/${seg[2]}`, rev: Number(seg[4]), parentRev: Number(seg[4]) - 1, message: 'mock change' },
      files: [{ path: 'skills/demo/SKILL.md', status: 'modified', before, after: before.replace('Step two.', 'Step two, better.') }],
    })
  }
  if (seg[0] === 'packs' && seg[3] === 'revisions')
    return json(res, 200, [{ pack: `${seg[1]}/${seg[2]}`, rev: 2, parentRev: 1, state: 'live', authorEmail: 'riley@example.com', authorKind: 'human', message: 'mock change', sha256: 'mock', createdAt: iso(0) }])
  if (p === '/user/profile' && m === 'GET') return json(res, 200, { settings: mockPacks.settings })
  if (p === '/user/profile' && m === 'PUT') {
    mockPacks.settings = body.settings
    return noContent(res)
  }
  if (p === '/settings/modules' && m === 'GET') return json(res, 200, mockModuleSettings)
  const settingsOf = /^\/settings\/modules\/([^/]+)$/.exec(p)
  if (settingsOf && m === 'PUT') {
    const settings = mockModuleSettings.find((x) => x.id === settingsOf[1])?.settings ?? []
    const changed = settings.filter((s) => s.key in body)
    const problems = Object.fromEntries(changed.flatMap((s) => { const bad = body[s.key] === null ? undefined : problemOf(s, body[s.key]); return bad ? [[s.key, bad]] : [] }))
    if (Object.keys(problems).length) return json(res, 400, { error: 'invalid_settings', message: 'Nothing was saved. Check the marked settings.', settings: problems })
    for (const s of changed) {
      const text = body[s.key] as string | null
      s.saved = text === null ? undefined : { value: text, by: 'riley@example.com', at: new Date().toISOString() }
      if (s.source !== 'helm') Object.assign(s, { value: text ?? s.default, source: text === null ? 'default' : 'saved' })
    }
    return noContent(res)
  }

  // ---- access (Settings › Access, read-only) ----
  if (p === '/access/catalog' && m === 'GET') return json(res, 200, accessCatalog)
  if (p === '/access/roles' && m === 'GET') return json(res, 200, accessRoles)
  if (p === '/access/bindings' && m === 'GET') return json(res, 200, accessBindings)
  if (p === '/access/people' && m === 'GET') {
    const email = url.searchParams.get('email')
    return json(res, 200, email ? accessPeople.filter((x) => x.email === email) : accessPeople)
  }

  if ((p === '/user/shared-policy' || /^\/sessions\/[^/]+\/shared-policy$/.test(p)) && (m === 'GET' || m === 'PATCH')) {
    for (const [k, v] of Object.entries((body?.overrides ?? {}) as Record<string, boolean | null>)) {
      if (v === null) delete mockSharedPolicy.overrides[k]
      else mockSharedPolicy.overrides[k] = v
    }
    const effective = Object.fromEntries(
      Object.keys(mockSharedPolicy.ceiling).map((k) => [
        k,
        mockSharedPolicy.ceiling[k] && (mockSharedPolicy.overrides[k] ?? mockSharedPolicy.defaults[k] ?? false),
      ]),
    )
    const vessel = p === '/user/shared-policy' ? undefined : decodeURIComponent(p.split('/')[2])
    return json(res, 200, { ...mockSharedPolicy, effective, shared: vessel ? st.sharedVessels.includes(vessel) : undefined })
  }
  if (p === '/user/credentials' && m === 'GET') return json(res, 200, st.credentials)
  if (p === '/user/credentials' && m === 'PUT') {
    applyCredential(st, body)
    return noContent(res)
  }
  if (p === '/user/credentials/github' && m === 'DELETE') {
    clearCredential(st, 'github')
    return noContent(res)
  }
  if (seg[0] === 'user' && seg[3] === 'tokens' && seg[2] === 'claude' && seg[4]) {
    const tokens = (st.credentials.claudeTokens as Loose[]) ?? []
    const i = tokens.findIndex((t) => t.id === seg[4])
    if (i < 0) return json(res, 404, { error: 'claude token not found' })
    if (m === 'PATCH') {
      if (body?.label !== undefined) tokens[i].label = body.label
      if (body?.default) tokens.forEach((t, j) => (t.default = j === i))
    } else if (m === 'DELETE') {
      const [gone] = tokens.splice(i, 1)
      if (gone.default && tokens.length > 0) tokens[Math.min(i, tokens.length - 1)].default = true
      Object.assign(st.credentials, { hasClaude: tokens.length > 0 })
    }
    return noContent(res)
  }
  if (p === '/user/credentials/claude/tokens' && m === 'POST') {
    const tokens = ((st.credentials.claudeTokens as Loose[]) ??= [])
    const tok = { id: `tok_mock${++st.seq}`, label: body?.label, default: tokens.length === 0, mode: String(body?.token).startsWith('sk-ant-api') ? 'api-key' : 'oauth' }
    tokens.push(tok)
    Object.assign(st.credentials, { hasClaude: true })
    return json(res, 201, tok)
  }
  if (p === '/user/credentials/claude/tokens' && m === 'DELETE') {
    Object.assign(st.credentials, { hasClaude: false, claudeTokens: [], claudeUsage: {} })
    return noContent(res)
  }
  if (p === '/user/credentials' && m === 'DELETE') {
    const kind = url.searchParams.get('kind') || ''
    clearCredential(st, kind)
    return noContent(res)
  }
  if (p === '/user/avatar') return noContent(res)
  // A slice of the OpenRouter catalog — enough to exercise the picker's search
  // (including a couple of vendor-prefixed ids), not the real ~300-entry list.
  if (p === '/models/openrouter' && m === 'GET')
    return json(res, 200, {
      fetchedAt: new Date().toISOString(),
      stale: false,
      models: st.openRouterModels,
    })

  // ---- chats ----
  const listedChats = () =>
    st.chats.filter((c) => !c.archived).map((c) => {
      const host = c.vessel || c.hostVessel
      const live = host ? st.sessions.find((s) => s.name === host) : undefined
      return { ...c, live, hostGone: !!host && !live, ...mockChatState(c, live) }
    })
  // The sidebar as the platform rules place it; a module's pins (pinRank) get the Pinned section.
  if (p === '/sidebar' && m === 'GET') return json(res, 200, placeSidebar(listedChats(), String(req.url), mockPinned))
  if (p === '/sidebar/rules') {
    const preview = m === 'PUT' ? placeSidebar(listedChats(), String(req.url), mockPinned) : undefined
    if (m === 'PUT' && !url.searchParams.has('dry')) st.sidebarRules = String(body?.src ?? '')
    return json(res, 200, { src: st.sidebarRules ?? '', platform: '# Poseidon\'s rules (served by the gateway)', org: '', warnings: [], stack: [], preview })
  }
  if (p === '/chats/images' && m === 'POST') {
    return json(res, 200, { id: `img-${st.seq++}`, filename: 'pasted.png', mime: 'image/png' })
  }
  if (seg[0] === 'chats' && seg.length >= 2) {
    const chatId = seg[1]
    if (seg[2] === 'tools' && seg[3] && m === 'GET') {
      const detail = MOCK_TOOL_DETAILS[Number(seg[3]) - 1]
      return detail ? json(res, 200, detail) : json(res, 404, { error: 'tool call not found' })
    }
    if (seg[2] === 'tools' && m === 'GET') {
      const after = Number(url.searchParams.get('after') || 0)
      const events = mockToolEvents(chatId, st.messages[chatId] ?? [])
      return json(res, 200, { items: events.filter((e) => e.id > after) })
    }
    if (seg[2] === 'messages' && m === 'GET') {
      // Mirrors the gateway's paging: `limit` takes the newest window (ending
      // just before `before`), no `limit` the whole transcript.
      // Like the gateway, only turns the agent wrote down are fork anchors.
      const all = (st.messages[chatId] ?? []).map((msg) => ({ ...msg, forkable: msg.role === 'user' || msg.role === 'assistant' }))
      const limit = Number(url.searchParams.get('limit') || 0)
      if (limit <= 0) return json(res, 200, { items: all })
      const before = Number(url.searchParams.get('before') || 0)
      const upto = before > 0 ? all.filter((msg) => msg.seq < before) : all
      const items = upto.slice(Math.max(0, upto.length - limit))
      const lastCompaction = all.findLast((msg) => msg.role === 'system' && msg.text.startsWith('Context compacted'))?.seq ?? 0
      const first = all.find((msg) => msg.role === 'assistant' && msg.usage && msg.seq > lastCompaction)?.usage
      return json(res, 200, {
        items,
        hasMore: items.length < upto.length,
        oldestSeq: items[0]?.seq ?? 0,
        contextBaseline: before > 0 || !first ? undefined : first.input + first.cacheRead + first.cacheCreation,
      })
    }
    if (seg[2] === 'stream') return sse(res)
    if (seg[2] === 'shares') {
      const list = (st.shares[chatId] ??= [])
      if (m === 'POST') {
        const u = st.users.find((x) => x.id === body?.userId)
        if (!u) return json(res, 404, { error: 'not_found' })
        const had = list.find((x) => x.id === u.id && x.via === 'share')
        const role = body?.role ?? had?.role ?? 'viewer'
        st.shares[chatId] = list.filter((x) => x.id !== u.id)
        st.shares[chatId].push({ ...u, role, via: 'share', sharedBy: had?.sharedBy ?? { id: st.user.id, email: st.user.email, name: st.user.name }, sharedAt: had?.sharedAt ?? new Date().toISOString() })
        const vessel = st.chats.find((x) => x.id === chatId)?.vessel
        if (role === 'collaborator' && vessel && !st.sharedVessels.includes(vessel)) st.sharedVessels.push(vessel)
      }
      if (m === 'DELETE' && seg[3]) st.shares[chatId] = list.filter((x) => x.id !== decodeURIComponent(seg[3]) || x.via === 'posted')
      return json(res, 200, describeShares(st, chatId))
    }
    if (seg[2] === 'visibility' && m === 'PUT') {
      const c = st.chats.find((x) => x.id === chatId)
      if (!c) return json(res, 404, { error: 'not_found' })
      if (body?.visibility === 'org') c.visibility = 'org'
      else delete c.visibility
      return noContent(res)
    }
    if (seg[2] === 'rewind' && m === 'POST') {
      const seq = Number(body?.seq || 0)
      const list = st.messages[chatId] ?? []
      const target = list.find((msg) => msg.seq === seq)
      if (!target) return json(res, 404, { error: 'no_such_message', message: 'that message is not in this conversation' })
      if (target.role !== 'user') return json(res, 409, { error: 'not_rewindable', message: 'only your own messages can be retried' })
      st.messages[chatId] = list.filter((msg) => msg.seq < seq)
      return json(res, 200, { rewound: list.length - st.messages[chatId].length })
    }
    if (seg[2] === 'fork' && m === 'POST') {
      const src = st.chats.find((x) => x.id === chatId)
      if (!src?.vessel) return json(res, 409, { error: 'not_forkable', message: 'this conversation has no live session to fork' })
      const id = `chat-fork-${++st.seq}`
      const sessionKey = `chat-${Math.random().toString(16).slice(2, 14)}`
      const title = (src.title ?? '').startsWith('Fork: ') ? src.title! : `Fork: ${src.title || src.preview || src.vessel}`
      const now = new Date().toISOString()
      st.chats.unshift({ id, source: 'dashboard', vessel: src.vessel, sessionKey, title, parentChatId: src.parentChatId, createdAt: now, lastActive: now })
      const fromSeq = Number(body?.fromSeq || 0)
      st.messages[id] = (st.messages[chatId] ?? []).filter((msg) => !fromSeq || msg.seq <= fromSeq).map((msg) => ({ ...msg }))
      return json(res, 201, { id, title, vessel: src.vessel, sessionKey, parentId: src.parentChatId ?? '', messages: st.messages[id].length, fromSeq: fromSeq || undefined })
    }
    if (seg[2] === 'images' && seg[3]) {
      // Deterministic placeholder so the transcript lightbox is exercisable in
      // mock mode — hue is derived from the image id so each one looks distinct.
      const id = seg[3]
      let hue = 0
      for (let i = 0; i < id.length; i++) hue = (hue * 31 + id.charCodeAt(i)) % 360
      const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="960" height="600"><rect width="960" height="600" fill="hsl(${hue} 60% 45%)"/><text x="480" y="310" font-family="monospace" font-size="48" fill="white" text-anchor="middle">${id}</text></svg>`
      res.statusCode = 200
      res.setHeader('Content-Type', 'image/svg+xml')
      return res.end(svg)
    }
    // The caller's own read marker: POST acknowledges the chat, DELETE is "mark
    // as unread". One flag here stands in for the gateway's per-user chat_members
    // read_at, which is enough — the mock has a single user.
    if (seg[2] === 'read' && (m === 'POST' || m === 'DELETE')) {
      const c = st.chats.find((x) => x.id === chatId)
      if (c) c.unread = m === 'DELETE'
      return noContent(res)
    }
    // The real pass runs in the vessel's pod and lands seconds later; so does this one.
    if (seg[2] === 'retitle' && m === 'POST') {
      const c = st.chats.find((x) => x.id === chatId)
      if (!c) return json(res, 404, { error: 'not_found' })
      setTimeout(() => {
        c.title = `Retitled at ${new Date().toLocaleTimeString()}`
      }, 3000)
      res.statusCode = 202
      return res.end()
    }
    // The conversation's own open/done flag: POST closes it, DELETE re-opens it.
    if (seg[2] === 'complete' && (m === 'POST' || m === 'DELETE')) {
      const c = st.chats.find((x) => x.id === chatId)
      if (c) c.completed = m === 'POST'
      return noContent(res)
    }
    // Self-service list membership for a chat the caller doesn't own: POST is
    // "add to my list", DELETE is "remove from my list". Removal unlinks the
    // caller and nothing else — the vessel and its sessions stay, which is what
    // separates it from DELETE /chats/{id} below. The caller's own chat is
    // listed by authorship and can only be deleted, hence the 409.
    if (seg[2] === 'list' && (m === 'POST' || m === 'DELETE')) {
      const c = st.chats.find((x) => x.id === chatId)
      if (!c) return json(res, 404, { error: 'not_found' })
      if (m === 'POST') {
        c.inMyList = true
        return noContent(res)
      }
      if (!c.ownerEmail) return json(res, 409, { error: 'chat_owned' })
      st.chats = st.chats.filter((x) => x.id !== chatId)
      delete st.messages[chatId]
      return noContent(res)
    }
    if (seg.length === 2 && m === 'DELETE') {
      deleteChat(st, chatId)
      return noContent(res)
    }
    if (seg.length === 2 && m === 'GET') {
      const c = st.chats.find((x) => (x.sessionKey || x.vessel || x.id) === chatId || x.id === chatId)
      return c ? json(res, 200, { ...c, inMyList: true }) : json(res, 404, { error: 'not_found' })
    }
  }

  // ---- navigation: each badge counted from the mock's own list, as the tabs once did ----
  if (p === '/navigation' && m === 'GET') return json(res, 200, await buildNavigation(req, st, mods))

  // ---- inbox ----
  if (p === '/inbox' && m === 'GET') {
    const asked = url.searchParams.get('owner') || st.user.id
    const owner = (st.users.find((u) => u.id === asked)?.email ?? st.user.email).toLowerCase()
    return json(res, 200, buildInbox(st, owner, mods))
  }

  // ---- sessions ----
  if (p === '/sessions' && m === 'GET') {
    const items = st.sessions
    if (url.searchParams.get('view') === 'summary') return json(res, 200, { items: items.map(summarize) })
    return json(res, 200, { items })
  }
  if (p === '/sessions' && m === 'POST') {
    return json(res, 200, createSession(st, body))
  }
  if (p === '/sessions/reorder' && m === 'POST') {
    applyOrder(st, body?.order ?? [])
    return noContent(res)
  }
  if (seg[0] === 'sessions' && seg.length >= 2) {
    const name = decodeURIComponent(seg[1])
    const s = st.sessions.find((x) => x.name === name)
    const action = seg[2]

    // Like the gateway, only a single-session read resolves whose login the pod spends and its packs.
    if (!action && m === 'GET') {
      if (!s) return json(res, 404, { error: 'not_found' })
      return json(res, 200, {
        ...s,
        logins: [...sessionLogins(st, s), ...(mods.logins?.(s.name) ?? [])],
        packs: s.packs ?? {
          packs: ['org/example', 'user/riley'],
          updates: [{ pack: 'org/example', change: 'newer', from: 3, to: 4 }, { pack: 'user/riley', change: 'mcp-added', server: 'Sentry' }, { change: 'mcp-connected', server: 'Filesystem' }],
          skills: profileSkills.map(({ name, description }) => ({ name, description })).sort((a, b) => a.name.localeCompare(b.name)),
        },
      })
    }
    if (!action && m === 'DELETE') {
      st.sessions = st.sessions.filter((x) => x.name !== name)
      st.chats = st.chats.filter((c) => c.vessel !== name)
      return noContent(res)
    }
    if (!s) return json(res, 404, { error: 'not_found' })

    switch (action) {
      case 'credentials':
        if (!body?.module || body.module === 'claude') (st.sessionTokens ??= {})[s.name] = body?.tokenId
        return json(res, 200, { ...s, logins: sessionLogins(st, s) })
      case 'prompt':
        sendPrompt(st, s, body)
        return noContent(res)
      case 'answer':
        answerQuestion(st, s, body)
        return noContent(res)
      case 'dismiss-question':
        s.pendingQuestions = []
        return json(res, 200, s)
      case 'dismiss-draft-pr': {
        const repo = url.searchParams.get('repo')
        const number = url.searchParams.get('number')
        if (repo && number) st.dismissedDraftPrs.push(`${repo}#${number}`)
        return json(res, 200, s)
      }
      case 'wake':
        s.phase = 'Running'
        s.ready = true
        s.url = `https://${s.name}.poseidon.local/`
        return json(res, 200, s)
      case 'restart':
      case 'machine':
        return json(res, 200, s)
      case 'workstate':
        s.workState = body?.workState
        return json(res, 200, s)
      case 'tags':
        s.tags = (body?.tags ?? []).map((t: string) => t.trim()).filter(Boolean)
        return json(res, 200, s)
      case 'reassign': {
        s.ownerEmail = body?.email
        s.ownerName = body?.name || s.ownerName
        return json(res, 200, s)
      }
      case 'decomposition':
        if (body?.action === 'approve') s.workState = 'building'
        delete s.proposal
        return json(res, 200, s)
      case 'sleep-settings': {
        if (body?.idleTimeoutMinutes !== undefined) s.idleTimeoutMinutes = body.idleTimeoutMinutes
        if (body?.extendHours !== undefined) {
          // Mirrors extendDeadline: stack on the live deadline, 0 cancels.
          const live = s.keepWarmUntil ? new Date(s.keepWarmUntil).getTime() : 0
          const from = Math.max(Date.now(), live)
          s.keepWarmUntil = body.extendHours ? new Date(from + body.extendHours * 3_600_000).toISOString() : undefined
        }
        if (body?.retainDays !== undefined) {
          const live = s.retainUntil ? new Date(s.retainUntil).getTime() : 0
          const until = Math.min(Math.max(Date.now(), live) + body.retainDays * 86_400_000, Date.now() + 90 * 86_400_000)
          s.retainUntil = new Date(until).toISOString()
        }
        return json(res, 200, s)
      }
    }
  }

  if (seg[0] === 'transcripts' && seg[1] === 'chats' && seg[2]) {
    const c = st.chats.find((x) => x.id === decodeURIComponent(seg[2]))
    const reaped = !!c?.vessel && !st.sessions.some((x) => x.name === c.vessel)
    // Like the gateway: your own chat once its vessel is gone, anyone else's at any time.
    const restorable = reaped || !!c?.ownerEmail
    if (seg[3] === 'restore' && m === 'POST') {
      if (!c || !restorable) return json(res, 409, { error: 'not_restorable', message: 'nothing to restore' })
      return json(res, 201, !c.ownerEmail && !c.archived ? resumeVessel(st, c) : restoreChat(st, c, !!c.ownerEmail))
    }
    // The payout-cron chat ran on another model, so its gone header names the one the transcripts module recorded.
    const agent = c?.vessel === 'ves-payout-cron'
      ? { harness: 'claude', model: 'claude-sonnet-5', effort: 'high' }
      : { harness: 'claude', model: 'claude-opus-5-5' }
    return json(res, 200, restorable
      ? { snapshot: { updatedAt: c?.lastActive, size: 482_113, harness: agent.harness }, agent, restorable: true }
      : { snapshot: null, restorable: false })
  }

  // Unhandled — surface it so missing routes are obvious while iterating.
  console.warn(`[mock] unhandled ${m} ${p}`)
  return json(res, 404, { error: 'not_found', message: `mock has no route for ${m} ${p}` })
}

// --- behaviours ------------------------------------------------------------

// mockToolEvents is the quota chat's turn as its tool log, timed off the turn's opening prompt.
function mockToolEvents(chatId: string, messages: { role: string; createdAt?: string }[]): ToolEvent[] {
  const start = messages.find((m) => m.role === 'user')?.createdAt
  if (chatId !== 'chat-ves-budget-cap' || !start) return []
  const t0 = new Date(start).getTime()
  const at = (min: number) => new Date(t0 + min * 60_000).toISOString()
  const steps: Omit<ToolEvent, 'id' | 'at'>[] = [
    { tool: 'Grep', verb: 'Search', target: 'MaxBudget in quota', result: '3 files', durationMs: 212 },
    { tool: 'Read', verb: 'Read', target: 'quota/config.go', result: '212 lines', durationMs: 18 },
    { tool: 'Edit', verb: 'Edit', target: 'quota/config.go', result: '+3 −1', additions: 3, deletions: 1, durationMs: 41 },
    { tool: 'Write', verb: 'Write', target: 'quota/config_test.go', result: '+17', additions: 17, durationMs: 37 },
    { tool: 'Bash', verb: 'Run', target: 'go test ./quota/...', summary: 'Run the budget tests', result: '42 passed', outcome: 'ok', durationMs: 48_300 },
    { tool: 'Bash', verb: 'Open', target: 'pull request', summary: 'Open the budget cap PR as a draft', result: '#412', outcome: 'ok', durationMs: 3_420 },
  ]
  return steps.map((s, i) => ({ ...s, id: i + 1, at: at(1 + i * 2), hasDetail: !!MOCK_TOOL_DETAILS[i] }))
}

// MOCK_TOOL_DETAILS is each of mockToolEvents' steps whole, by position.
const MOCK_TOOL_DETAILS: ToolEventDetail[] = [
  { input: 'path: /data/workspace/quota\npattern: MaxBudget', output: 'quota/config.go\nquota/budget.go\nquota/budget_test.go' },
  {
    input: 'file_path: /data/workspace/quota/config.go',
    output: 'package quota\n\n// MaxBudget caps what one run may spend, in cents.\nconst MaxBudget = 2_000_00\n\nfunc (c Config) Budget() int {\n\treturn min(c.Requested, MaxBudget)\n}',
  },
  {
    input: 'file_path: /data/workspace/quota/config.go',
    diff: ['@@ -2,6 +2,8 @@', ' ', ' // MaxBudget caps what one run may spend, in cents.', '-const MaxBudget = 2_000_00', '+const MaxBudget = 5_000_00', '+', '+// Raised to cover larger batch runs.', ' ', ' func (c Config) Budget() int {'],
  },
  {
    input: 'file_path: /data/workspace/quota/config_test.go',
    diff: [
      '+package quota',
      '+',
      '+import "testing"',
      '+',
      '+func TestBudgetIsCapped(t *testing.T) {',
      '+\tif got := (Config{Requested: 9_000_00}).Budget(); got != MaxBudget {',
      '+\t\tt.Fatalf("Budget() = %d", got)',
      '+\t}',
      '+}',
      '+',
      '+func TestBudgetPassesSmallRequests(t *testing.T) {',
      '+\tfor _, want := range []int{0, 1, 4_999_99} {',
      '+\t\tif got := (Config{Requested: want}).Budget(); got != want {',
      '+\t\t\tt.Fatalf("Budget(%d) = %d", want, got)',
      '+\t\t}',
      '+\t}',
      '+}',
    ],
  },
  {
    input: 'cd /data/workspace/quota &&\n  go test ./... -run Budget -count=1',
    output: 'ok  \tgithub.com/example-org/quota\t0.214s\nok  \tgithub.com/example-org/quota/budget\t0.108s',
  },
  {
    input: "poseidon-api /agent/pr/open -X POST -d '{\"repo\":\"example-org/quota\",\"title\":\"fix(quota): raise budget cap to 5k\"}'",
    output: '{"url":"https://github.com/example-org/quota/pull/412","number":412}',
  },
]

// mockGet runs one GET through the mock's own router and returns its JSON, or undefined off a 2xx.
async function mockGet(req: Connect.IncomingMessage, st: MockState, mods: MockModules, path: string): Promise<Body> {
  let status = 200
  let text = ''
  const sink = {
    set statusCode(v: number) {
      status = v
    },
    get statusCode() {
      return status
    },
    setHeader() {},
    end(t?: string) {
      text = t ?? ''
    },
  } as unknown as ServerResponse
  await handle(Object.assign(Object.create(req), { url: path, method: 'GET' }), sink, st, mods)
  return status < 300 && text ? JSON.parse(text) : undefined
}

async function buildNavigation(req: Connect.IncomingMessage, st: MockState, mods: MockModules) {
  const me = st.user.email.toLowerCase()
  const tabs: Record<string, { count?: number; highlight?: boolean; available: boolean }> = {}
  const put = (tab: string, count: number, highlight = false) => (tabs[tab] = { count, highlight, available: true })
  const items = async (path: string): Promise<Body[] | undefined> => {
    const r = await mockGet(req, st, mods, path)
    return Array.isArray(r) ? r : r?.items ?? undefined
  }
  const runs = await items('/runs')
  if (runs) {
    const proposed = runs.filter((r: Body) => r.status === 'proposed')
    put('runs', proposed.length, proposed.some((r: Body) => (r.authorEmail ?? '').toLowerCase() === me))
  }
  for (const [tab, [count, highlight]] of Object.entries((await mods.navBadges?.(me, items)) ?? {})) put(tab, count, highlight)
  return { tabs, generatedAt: new Date().toISOString() }
}

// summarize is the gateway's ?view=summary row: bodies dropped, a parked split's size and the
// overlays' needs-you folded in.
function summarize(s: Body): Body {
  const held = ['pendingRuns', 'pendingMcpChanges', 'pendingQuestions'].some((k) => (s[k]?.length ?? 0) > 0)
  const out: Body = { ...s, needsYou: held || !!s.proposal }
  if (s.proposal) {
    const subtasks = s.proposal.subtasks ?? []
    out.proposalSize = { subtasks: subtasks.length, detached: subtasks.filter((t: Body) => t.detached).length }
  }
  for (const k of ['proposal', 'split', 'pendingRuns', 'pendingMcpChanges', 'pendingQuestions', 'exposedUrls',
    'suggestedReplies'])
    delete out[k]
  if (s.chats)
    out.chats = Object.fromEntries(
      Object.entries(s.chats as Record<string, ChatLiveState>).map(([id, live]) => [id, { ...live, waitingReason: undefined, model: undefined, effort: undefined }]),
    )
  if (!s.draft) delete out.prompt
  return out
}

// buildInbox stands in for gateway/internal/inbox: core's buckets from the state, each module's from mods.
function buildInbox(st: MockState, owner: string, mods: MockModules) {
  const owns = (s: Session) => (s.ownerEmail || '').toLowerCase() === owner
  const approvals = st.sessions
    .filter((s) => owns(s) && s.proposal)
    .map((s) => ({ kind: 'approval', title: s.summary, vessel: s.name, reason: 'decomposition awaiting approval', updatedAt: s.lastActive }))
  const blocked = st.sessions
    .filter((s) => owns(s) && (s.phase === 'Failed' || (s.prs || []).some((pr) => pr.state === 'closed')))
    .map((s) => ({ kind: 'blocked', title: s.summary, vessel: s.name, reason: s.phase === 'Failed' ? 'session failed' : 'PR closed without merging' }))
  const questions = st.sessions
    .map((s) => ({ s, waiting: s.phase === 'Running' ? Object.values(s.chats ?? {}).find((a) => a.activity === 'waiting') : undefined }))
    .filter(({ s, waiting }) => owns(s) && ((s.pendingQuestions?.length ?? 0) > 0 || waiting))
    .map(({ s, waiting }) => ({ kind: 'question', title: s.summary, vessel: s.name, reason: s.pendingQuestions?.[0]?.questions?.[0]?.question || waiting?.waitingReason || '', updatedAt: waiting?.activitySince }))

  const idleChats: InboxItem[] = []
  for (const c of st.chats) {
    const s = st.sessions.find((x) => x.name === c.vessel)
    if (!s || !owns(s)) continue
    if ((s.chats?.[c.id]?.activity ?? 'idle') !== 'idle') continue
    const msgs = st.messages[c.id] || []
    if (!msgs.length || msgs[msgs.length - 1].role !== 'assistant') continue
    idleChats.push({ kind: 'idle_chat', title: c.title || c.preview || c.id, vessel: c.vessel, sessionKey: c.sessionKey, chatId: c.id, reason: 'agent replied; your turn', updatedAt: c.lastActive })
  }

  // Static asks/reviews are attributed to the signed-in user only, so the
  // owner-switcher visibly changes the result.
  const mine = owner === st.user.email.toLowerCase()
  const fromModules = mods.inbox?.(owner, mine) ?? []
  // Draft PRs awaiting the owner's ready-for-review flip. Static: the mirror they really come from is written by the
  // `pull_request` webhook, which the mock has no state for. This is the one
  // bucket whose rows carry both actions (Chat to the session, Clear to drop the
  // card), so it's what exercises the shared action rail.
  const draftPrs = (
    mine
      ? [
          { kind: 'draft_pr', title: 'Make the billing tests deterministic', vessel: st.sessions[0]?.name, repo: 'example-org/poseidon', number: 692, url: 'https://github.com/example-org/poseidon/pull/692', reason: 'draft — review and mark ready' },
          { kind: 'draft_pr', title: 'CSV export for the order ledger', vessel: st.sessions[0]?.name, repo: 'example-org/example-web', number: 2308, url: 'https://github.com/example-org/example-web/pull/2308', reason: 'draft — review and mark ready' },
        ]
      : []
  ).filter((it) => !st.dismissedDraftPrs.includes(`${it.repo}#${it.number}`))

  const writeRuns: InboxItem[] = st.runs
    .filter((r) => r.status === 'proposed' && r.authorEmail?.toLowerCase() === owner.toLowerCase())
    .map((r) => ({ kind: 'write_run', title: r.slug, vessel: r.vesselName, runId: r.id, sessionKey: r.sessionKey, reason: r.intent, updatedAt: r.createdAt }))

  // The gateway sends every bucket of a feature that is on, empty or not; the dashboard
  // hides a section only when its key is absent (a module switched off).
  const packProposals: InboxItem[] =
    (st.packProposal?.state ?? 'proposed') === 'proposed'
      ? [{ kind: 'pack_proposal', title: 'user/riley: add Sentry MCP server', vessel: 'ves-budget-cap', pack: 'user/riley', rev: 12, reason: 'Proposal 12 waits for your approval', updatedAt: iso(25) }]
      : []
  const buckets = { approvals, writeRuns, packProposals, mcpChanges: [], questions, blocked, idleChats, ...Object.fromEntries(fromModules.map((b) => [b.bucket, b.items])), draftPrs }
  return {
    owner,
    buckets,
    counts: {
      approval: approvals.length,
      write_run: writeRuns.length,
      pack_proposal: packProposals.length,
      mcp_change: 0,
      question: questions.length,
      blocked: blocked.length,
      idle_chat: idleChats.length,
      ...Object.fromEntries(fromModules.map((b) => [b.kind, b.items.length])),
      draft_pr: draftPrs.length,
    },
  }
}

// sendPrompt appends the user's message to the chat transcript, flips the
// session to busy, and schedules a canned assistant reply so the conversation
// view feels alive while you iterate.
function sendPrompt(st: MockState, s: Session, body: Body) {
  const chat = findChat(st, s, body)
  // A module-spawned session has a transcript but no chat row.
  const chatId = chat?.id ?? (st.messages[`chat-${s.name}`] ? `chat-${s.name}` : undefined)
  const key = chatId ?? s.chat ?? ''
  if (chatId) {
    const list = (st.messages[chatId] ??= [])
    list.push({ role: 'user', text: body?.prompt ?? '', seq: list.length, createdAt: iso(0) })
  }
  setActivity(s, key, 'busy', iso(0))

  setTimeout(() => {
    if (chatId) {
      const list = (st.messages[chatId] ??= [])
      list.push({
        role: 'assistant',
        text: `Got it — working on: “${(body?.prompt ?? '').slice(0, 80)}”. (mock reply)`,
        seq: list.length,
        createdAt: new Date().toISOString(),
      })
    }
    setActivity(s, key, 'idle', undefined)
    if (chat) chat.lastActive = new Date().toISOString()
    s.lastActive = new Date().toISOString()
  }, 1600)
}

function setActivity(s: Session, chatId: string, activity: Activity, since?: string) {
  if (!chatId) return
  const chats = (s.chats ??= {})
  const { model, effort } = chats[chatId] ?? {}
  chats[chatId] = { activity, activitySince: since, model, effort }
}

// describeShares mirrors GET /api/chats/{id}/shares: the vessel parts only for the host vessel's owner,
// hostOwner only for the author, inheritsFrom for an unlisted chat under a same-author listed one.
function describeShares(st: MockState, chatId: string) {
  const chat = st.chats.find((c) => c.id === chatId)
  const items = st.shares[chatId] ?? []
  const host = chat?.vessel ? st.sessions.find((s) => s.name === chat.vessel) : undefined
  const owns = host && host.ownerEmail === st.user.email
  const hostOwner = chat && !chat.ownerEmail && host && !owns ? st.users.find((u) => u.email === host.ownerEmail) : undefined
  let from = chat
  while (from?.inMyList === false && from.parentChatId) {
    const parent = st.chats.find((c) => c.id === from!.parentChatId)
    if (!parent || parent.ownerEmail !== chat?.ownerEmail) break
    from = parent
  }
  const fromTitle = from && (from.title || st.sessions.find((s) => s.name === from.vessel)?.summary || from.vessel || 'Untitled chat')
  const extra = {
    ...(hostOwner ? { hostOwner } : {}),
    ...(from && from !== chat && fromTitle ? { inheritsFrom: { id: from.id, title: fromTitle } } : {}),
  }
  if (!chat || !host || !owns) return { items, visibility: chat?.visibility ?? 'private', vessel: null, ...extra }
  const shared = st.sharedVessels.includes(host.name)
  const children = new Set<string>()
  const walk = (id: string) => {
    for (const c of st.chats.filter((x) => x.parentChatId === id)) {
      if (c.vessel && c.vessel !== host.name) children.add(c.vessel)
      walk(c.id)
    }
  }
  walk(chatId)
  const listedEditors = new Set(items.filter((x) => x.role === 'collaborator').map((x) => x.id))
  const vesselPeople = new Map<string, { id: string; email: string; name: string }>()
  for (const c of st.chats.filter((x) => x.vessel === host.name && x.id !== chatId && !x.ownerEmail)) {
    for (const r of st.shares[c.id] ?? []) {
      if (r.role === 'collaborator' && !listedEditors.has(r.id)) vesselPeople.set(r.id, { id: r.id, email: r.email, name: r.name })
    }
  }
  return {
    items,
    visibility: chat.visibility ?? 'private',
    vessel: { name: host.name, shared, childVessels: children.size },
    vesselPeople: [...vesselPeople.values()],
    ...extra,
  }
}

// findChat resolves a turn action's target like the gateway: chatId, else the vessel's own chat.
function findChat(st: MockState, s: Session, body: Body) {
  if (body?.chatId) return st.chats.find((c) => c.id === body.chatId)
  return st.chats.find((c) => c.vessel === s.name && !c.sessionKey)
}

function answerQuestion(st: MockState, s: Session, body: Body) {
  const asked = s.pendingQuestions?.find((q) => q.id === body?.questionId)
  const chat = asked?.chatId ? st.chats.find((c) => c.id === asked.chatId) : findChat(st, s, body)
  const key = chat?.id ?? asked?.chatId ?? ''
  s.pendingQuestions = (s.pendingQuestions ?? []).filter((q) => q.id !== body?.questionId)
  setActivity(s, key, 'busy', iso(0))
  if (chat) {
    const list = (st.messages[chat.id] ??= [])
    const picked = (body?.responses ?? []).flatMap((r: Body) => r.selected ?? []).join(', ')
    list.push({ role: 'user', text: picked || body?.responses?.[0]?.other || '(answered)', seq: list.length, createdAt: iso(0) })
  }
  setTimeout(() => setActivity(s, key, 'idle', undefined), 1200)
}

let createCount = 0
export function createSession(st: MockState, body: Body): MockSession {
  const id = ++createCount
  const name = `ves-new-${id}`
  const s: MockSession = {
    name,
    summary: (body?.prompt ?? 'New chat').slice(0, 50),
    prompt: body?.prompt ?? '',
    model: body?.model,
    harness: body?.harness,
    agentMode: body?.agentMode ?? 'build',
    mode: body?.mode ?? 'cli',
    phase: 'Running',
    ready: true,
    chat: `chat-${name}`,
    chats: { [`chat-${name}`]: { activity: 'busy', activitySince: iso(0) } },
    workState: 'building',
    ownerName: st.user.name,
    ownerEmail: st.user.email,
    createdAt: new Date().toISOString(),
    lastActive: new Date().toISOString(),
    url: `https://${name}.poseidon.local/`,
  }
  st.sessions.unshift(s)
  const chatId = `chat-${name}`
  st.chats.unshift({ id: chatId, source: 'dashboard', vessel: name, createdAt: s.createdAt, lastActive: s.createdAt })
  st.messages[chatId] = body?.prompt
    ? [{ role: 'user', text: body.prompt, seq: 0, createdAt: s.createdAt }]
    : []
  // Canned first reply.
  setTimeout(() => {
    ;(st.messages[chatId] ??= []).push({
      role: 'assistant',
      text: 'On it — spinning up. (mock reply)',
      seq: (st.messages[chatId]?.length ?? 0),
      createdAt: new Date().toISOString(),
    })
    setActivity(s, chatId, 'idle', undefined)
  }, 1600)
  return s
}

// resumeVessel mirrors the transcripts module on the viewer's own expired chat: its vessel is created under its old
// name a moment later, then boots, and a note in the same chat says it is back.
function resumeVessel(st: MockState, from: Chat): { vessel: string; chatId: string } {
  const name = from.vessel!
  setTimeout(() => {
    const now = new Date().toISOString()
    const s = {
      name, summary: from.title ?? name, mode: 'cli' as const, phase: '' as Session['phase'], ready: false, chat: from.id,
      ownerName: st.user.name, ownerEmail: st.user.email, createdAt: now, lastActive: now,
    }
    st.sessions.unshift(s)
    setTimeout(() => {
      Object.assign(s, { phase: 'Running', ready: true })
      const messages = (st.messages[from.id] ??= [])
      messages.push({
        role: 'system', seq: messages.length, createdAt: new Date().toISOString(), origin: 'action',
        text: 'This chat is back. Its agent remembers the conversation up to its last finished turn; its workspace starts empty, without the repositories and uncommitted work it had.',
        action: { kind: 'transcripts.restored', url: '', label: '' },
      })
    }, 6000)
  }, 3000)
  return { vessel: name, chatId: from.id }
}

// restoreChat mirrors the transcripts module: a new idle session whose chat opens on the old
// conversation, then a note linking back to it; fork is a teammate's chat.
function restoreChat(st: MockState, from: Chat, fork: boolean): { vessel: string; chatId: string } {
  const name = `ves-restored-${++createCount}`
  const now = new Date().toISOString()
  const title = fork ? `Fork: ${from.title ?? ''}` : from.title
  st.sessions.unshift({
    name, summary: title ?? name, mode: 'cli', phase: 'Running', ready: true, chat: `chat-${name}`,
    ownerName: st.user.name, ownerEmail: st.user.email, createdAt: now, lastActive: now, url: `https://${name}.poseidon.local/`,
  })
  const chatId = `chat-${name}`
  st.chats.unshift({ id: chatId, title, source: 'dashboard', vessel: name, createdAt: now, lastActive: now })
  const old = st.messages[from.id] ?? []
  st.messages[chatId] = [
    ...old.map((m, i) => ({ ...m, seq: i })),
    {
      role: 'system', seq: old.length, createdAt: now, origin: 'action',
      text: `${fork ? 'Forked' : 'Restored'} from **${from.title ?? 'the original chat'}**. The agent remembers this conversation; its workspace starts empty.`,
      action: { kind: 'transcripts.restored', url: `/chat/${from.id}`, label: 'Open the original chat' },
    },
  ]
  return { vessel: name, chatId }
}



export function applyOrder(st: MockState, order: { name?: string; itemId?: string }[]) {
  order.forEach((o, i) => {
    const s = st.sessions.find((x) => (o.itemId ? x.itemId === o.itemId : x.name === o.name))
    if (s) s.priority = i
  })
}

function deleteChat(st: MockState, chatId: string) {
  const chat = st.chats.find((c) => c.id === chatId)
  st.chats = st.chats.filter((c) => c.id !== chatId)
  delete st.messages[chatId]
  if (chat?.vessel && !chat.sessionKey) {
    st.sessions = st.sessions.filter((s) => s.name !== chat.vessel)
  }
}

function applyCredential(st: MockState, body: Body) {
  const c = st.credentials as Record<string, unknown>
  switch (body?.kind) {
    case 'github':
      if (body.token !== undefined) c.hasGitHub = !!body.token
      break
  }
}

function clearCredential(st: MockState, kind: string) {
  const c = st.credentials as Record<string, unknown>
  const map: Record<string, string> = {
    github: 'hasGitHub',
  }
  if (map[kind]) c[map[kind]] = false
}

// sse keeps an EventSource connection open with periodic heartbeats. The mock
// drives transcript updates through the polled messages endpoint instead of
// streaming deltas, so there are no content events to emit here.
// send writes a module's reply: JSON with its status, a stream of SSE frames, or a raw body.
function send(res: ServerResponse, reply: MockReply) {
  if ('stream' in reply) {
    sse(res)
    for (const frame of reply.stream) res.write(frame)
    return
  }
  const headers = Array.isArray(reply) ? reply[2] : reply.headers
  for (const [k, v] of Object.entries(headers ?? {})) res.setHeader(k, v)
  if ('body' in reply) {
    res.setHeader('Content-Type', reply.contentType)
    return res.end(reply.body)
  }
  return reply[0] === 204 ? noContent(res) : json(res, reply[0], reply[1])
}

export function sse(res: ServerResponse) {
  res.statusCode = 200
  res.setHeader('Content-Type', 'text/event-stream')
  res.setHeader('Cache-Control', 'no-cache')
  res.setHeader('Connection', 'keep-alive')
  res.write(': connected\n\n')
  const hb = setInterval(() => res.write(': hb\n\n'), 15_000)
  res.on('close', () => clearInterval(hb))
}

// mockChatState stands in for the gateway's chatstate.Derive, close enough to show every section.
// mockPinned is the platform's Pinned for a module that sets pinRank on its rows.
const mockPinned = { id: 'pinned', title: 'Pinned', when: (c: Chat) => (c as Loose).pinRank !== undefined, render: 'pinned' }

function mockChatState(c: Chat, live?: MockSession): Pick<Chat, 'state' | 'stateReason' | 'waitingOn'> {
  const own = !!live && c.id === live.chat
  const mine = live?.chats?.[c.id]
  const activity = mine?.activity
  const question = live?.pendingQuestions?.find((q) => q.chatId === c.id)?.questions[0]?.question
  const asking = live?.phase === 'Running' && activity === 'waiting'
  if (question || asking) return { state: 'you', stateReason: question || mine?.waitingReason || 'It is waiting on your reply' }
  if (live?.proposal) return { state: 'you', stateReason: `Approve splitting this into ${live.proposal.subtasks.length} child vessels` }
  if (live?.phase === 'Running' && activity === 'busy') return { state: 'working' }
  if (c.completed || (c.workState ?? (own ? live?.workState : undefined)) === 'done') return { state: 'done' }
  if (live?.phase === 'Failed') return { state: 'you', stateReason: 'Vessel failed' }
  if (live?.pendingRuns?.length) return { state: 'you', stateReason: 'A write waits for your approval' }
  const open = (c.prs ?? (own ? live?.prs : []) ?? [])
    .filter((p) => !p.draft && (!p.state || p.state === 'open'))
    .map((p) => `${p.repo.split('/').pop()}#${p.number}`)
  if (open.length) return { state: 'waiting', waitingOn: { who: open.join(', '), what: 'review and merge' } }
  return { state: 'open' }
}

// sessionLogins is what the gateway's claude and openrouter modules list for a session, plus one more login
// a deployment's module would add, as /api/mock/logins asks.
function sessionLogins(st: MockState, s: MockSession): Login[] {
  const tokens = (st.credentials.claudeTokens as Loose[]) ?? []
  const pinned = st.sessionTokens?.[s.name]
  const tok = tokens.find((t) => t.id === pinned) ?? tokens.find((t) => t.default) ?? tokens[0]
  const usage = (st.credentials.claudeUsage as Record<string, Loose> | undefined)?.[tok?.id]
  const windows = usage
    ? [
        usage.fiveHour && { label: '5h', used: usage.fiveHour.usedPercentage / 100, resetsAt: usage.fiveHour.resetsAt },
        usage.sevenDay && { label: 'Week', used: usage.sevenDay.usedPercentage / 100, resetsAt: usage.sevenDay.resetsAt },
      ].filter(Boolean)
    : undefined
  const out: Login[] = []
  if (tok) out.push({ module: 'claude', provider: 'Claude', account: tok.label || tok.id, tokenId: tok.id, mode: tok.mode, main: true, usage: windows })
  const count = st.mockLogins ?? 3
  if (count >= 2) out.push({ module: 'openrouter', provider: 'OpenRouter', account: st.user.email, mode: 'personal', main: false })
  if (count >= 3)
    out.push({
      module: 'acme',
      provider: 'Acme Agent',
      account: 'riley@example.com',
      tokenId: 'acme-1',
      mode: 'oauth',
      main: false,
      usage: [
        { label: 'Fast · 5h', used: 0.18, resetsAt: new Date(Date.now() + 2.5 * 3600e3).toISOString() },
        { label: 'Fast · Week', used: 0.64 },
        { label: 'Large · Week', used: 0.92 },
      ],
    })
  return out
}
