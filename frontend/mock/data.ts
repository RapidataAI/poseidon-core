import type {
  ChatLiveState,
  Session,
  Chat,
  Message,
  Phase,
  PR,
  MessageImageRef,
  ShareRecipient,
} from '../src/api/types.js'
import { CONVENTIONS_QUESTION } from './questionPreviews.js'
// Seed data for the standalone mock backend (see ./server.ts). This stands in
// for the Go gateway + Postgres + Kubernetes so the dashboard can be run and
// iterated on locally with `npm run dev:mock` — no vessels, no cluster.
//
// The shapes mirror gateway/internal/web/*.go (and src/api/types.ts). Edit this
// file to change the tasks you iterate against; the server holds it in memory
// and mutates it as you click around.

// A record of a module this file still seeds inline, and a session or chat with module fields on it: typed
// by the module where it is compiled in, loosely here so the core mock builds without it.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export type Loose = Record<string, any>
export type MockSession = Session & Loose
export type MockChat = Chat & Loose

const now = Date.now()
export const iso = (minsAgo: number) => new Date(now - minsAgo * 60_000).toISOString()

export interface MockState {
  // The reader's own sidebar rules (Settings › Sidebar).
  sidebarRules?: string
  user: { sub: string; id: string; email: string; name: string }
  suggestionsOn?: boolean
  // The maintenance switch; maintenanceAdmin false shows a non-admin's view (/api/mock/maintenance?admin=0).
  maintenance?: { on: boolean; message: string; endsAt?: string; changedBy?: string; changedAt: string }
  maintenanceAdmin?: boolean
  // An agent's pack proposal (user/riley proposal 12) as its person settles it.
  packProposal?: { state: 'proposed' | 'approved' | 'rejected'; decidedBy?: string; appliedRev?: number }
  autoDone?: string
  users: { id: string; email: string; name: string }[]
  // chat id -> who it is shared with, and as what.
  shares: Record<string, ShareRecipient[]>
  // Vessels that ever had an editor: shared mode stays on for good.
  sharedVessels: string[]
  sessions: MockSession[]
  chats: MockChat[]
  messages: Record<string, Message[]> // chat.id -> messages
  // runs backs the Runs tab (the write-run propose → approve → run loop). The
  // seed deliberately spans owners, because the tab's whole job is separating
  // the proposals waiting on YOU from the ones waiting on a teammate.
  runs: Loose[]
  credentials: Record<string, unknown>
  // How many logins a session's details list (/api/mock/logins?count=1|2|3), and each session's Claude token.
  mockLogins?: number
  sessionTokens?: Record<string, string>
  seq: number
  // Simulated gateway outage: while set, every prompt send answers 503 instead
  // of enqueueing, so the composer's retry queue can actually be exercised
  // (POST /api/mock/outage). The dashboard's whole resiliency story is invisible
  // against a backend that always answers.
  outage: boolean
  // Draft-PR cards cleared from the inbox, as "repo#number". The real signal is
  // an annotation on the Vessel; here it just has to survive the poll so the
  // Clear button visibly does something.
  dismissedDraftPrs: string[]
  // OpenRouter catalog slice the picker's search runs against.
  openRouterModels: { id: string; name: string; contextLength: number; promptPrice: number; completionPrice: number; free: boolean }[]
}

const RILEY = { id: 'user-riley', email: 'riley@example.com', name: 'Riley' }
const FLEET_REPOS = ['example-api', 'example-worker', 'example-web', 'example-infra']
const MONA = { id: 'user-mona', email: 'mona@example.com', name: 'Mona' }
const THEO = { id: 'user-theo', email: 'theo@example.com', name: 'Theo' }
const JIN = { id: 'user-jin', email: 'jin@example.com', name: 'Jin' }
const PERSEPHONE = { id: 'user-persephone', email: 'persephone.konstantinopoulou-wetherby@example.com', name: 'Persephone Konstantinopoulou-Wetherby' }

// Build a fresh state on every server start so a reload resets your tinkering.
export function seed(): MockState {
  const sessions: MockSession[] = [
    // building · busy · open PR — the happy active case
    sess({
      name: 'ves-budget-cap',
      summary: 'Raise the quota budget cap to 5k',
      prompt: 'fix the quota budget cap, it tops out too low',
      owner: RILEY,
      phase: 'Running',
      own: { activity: 'busy', activitySince: iso(3) },
      workState: 'building',
      createdAt: iso(40),
      lastActive: iso(1),
      prs: [pr('example/quota', 405, 'merged'), pr('example/quota', 408, 'closed'), pr('example/quota', 412, 'open'), pr('example/quota', 415, 'open'), pr('example/quota', 418, 'open')],
      split: { status: 'rejected', decidedBy: RILEY, decidedAt: iso(25) },
    }),
    // review · waiting (needs you) — blocked on a question
    sess({
      name: 'ves-flaky-tests',
      summary: 'Make the billing tests deterministic',
      prompt: 'the billing integration tests are flaky, make them deterministic',
      owner: MONA,
      phase: 'Running',
      own: {
        activity: 'waiting',
        activitySince: iso(12),
        waitingReason: 'Should I inject a clock into the proration service in this PR (it touches billing code), or land the two test fixes now and do the clock as a follow-up?',
      },
      workState: 'review',
      createdAt: iso(180),
      lastActive: iso(12),
      prs: [pr('example/backend', 1180, 'open')],
      tags: ['tests', 'billing'],
    }),
    // review · sleeping · open PR — resumes on wake
    sess({
      name: 'ves-dark-mode',
      summary: 'Dark mode for the settings page',
      prompt: 'settings page ignores the dark theme, fix it',
      owner: RILEY,
      phase: 'Sleeping',
      workState: 'review',
      createdAt: iso(1440),
      lastActive: iso(300),
      prs: [pr('example/frontend', 77, 'open')],
      tags: ['ui'],
    }),
    // done · merged badge — fully shipped
    sess({
      name: 'ves-export-csv',
      summary: 'CSV export for the order ledger',
      prompt: 'add a CSV export button to the order ledger',
      owner: THEO,
      phase: 'Running',
      workState: 'done',
      createdAt: iso(2880),
      lastActive: iso(120),
      prs: [pr('example/backend', 1150, 'merged')],
      tags: ['export'],
    }),
    // building · FAILED pod (needs you)
    sess({
      name: 'ves-oauth-refresh',
      summary: 'Refresh OAuth tokens before expiry',
      prompt: 'tokens expire mid-session, refresh them proactively',
      owner: JIN,
      phase: 'Failed',
      workState: 'building',
      createdAt: iso(220),
      lastActive: iso(95),
      tags: ['auth'],
    }),
    // building · decomposition proposal parked (needs you)
    sess({
      name: 'ves-search-rewrite',
      device: { name: 'ves-search-rewrite-android', phase: 'Ready' },
      summary: 'Rewrite search to use the new index',
      prompt: 'migrate search off the legacy index onto the new one',
      // Off the launch default, so the approval card's model line shows a real
      // inherited value rather than the same id every other session has.
      model: 'claude-sonnet-4-6',
      owner: RILEY,
      phase: 'Running',
      workState: 'building',
      createdAt: iso(60),
      lastActive: iso(20),
      proposal: {
        requestedAt: iso(20),
        autoBudget: { used: 5, limit: 5 },
        subtasks: [
          { repo: 'example/backend', goal: 'Build the new index writer', seedPrompt: 'implement the index writer against the new schema' },
          { repo: 'example/backend', goal: 'Swap the read path behind a flag', seedPrompt: 'route reads through the new index behind POSEIDON_NEW_SEARCH' },
          { repo: 'example/frontend', goal: 'Update the search UI ranking hints', seedPrompt: 'surface the new relevance scores in the results list', effort: 'low' },
        ],
      },
    }),
    // building · busy — another live one for the busy count
    sess({
      name: 'ves-latency-dash',
      summary: 'Query latency dashboard',
      prompt: 'build a dashboard panel for p99 query latency',
      model: 'claude-sonnet-4-6',
      owner: THEO,
      phase: 'Running',
      own: { activity: 'busy', activitySince: iso(6) },
      workState: 'building',
      createdAt: iso(75),
      lastActive: iso(1),
      tags: ['observability'],
    }),
    sess({
      name: 'ves-ranker-latency',
      summary: 'Cut ranker p95 latency',
      prompt: 'profile the recommendation ranker and cut p95 latency',
      model: 'claude-sonnet-4-6',
      owner: RILEY,
      phase: 'Running',
      workState: 'building',
      createdAt: iso(35),
      lastActive: iso(4),
      tags: ['perf'],
      replySuggestions: {
        '': {
          items: ['Merge the PR and deploy to prod today?', 'Run the load test against the staging catalog?', "What's the actual p95 latency now in production?"],
          at: iso(1),
        },
      },
    }),
    // A teammate's decomposition, shared with the caller: a parent plus one baby
    // chat. Both rows carry someone else's ownerEmail *and* nest, which is the
    // combination the sidebar row has to draw the owner avatar and the collapse
    // caret for at the same time.
    sess({
      name: 'ves-settlement-audit',
      device: { name: 'ves-settlement-audit-android', phase: 'Ready' },
      summary: 'Settlement lifecycle audit',
      prompt: 'audit the settlement lifecycle, orders are settling twice',
      owner: MONA,
      phase: 'Running',
      own: { activity: 'busy', activitySince: iso(2) },
      workState: 'building',
      createdAt: iso(300),
      lastActive: iso(1),
      tags: ['billing'],
      split: { status: 'approved', decidedBy: THEO, decidedAt: iso(150) },
    }),
    sess({
      name: 'ves-settlement-ledger',
      parentRef: 'ves-settlement-audit',
      summary: 'ledger: backfill settled_at',
      prompt: 'backfill settled_at for the orders the audit found',
      owner: MONA,
      phase: 'Running',
      workState: 'review',
      createdAt: iso(120),
      lastActive: iso(9),
      prs: [pr('example/backend', 1191, 'open')],
    }),
    // A shared vessel hosting two chats, with per-chat activity + a pending
    // AskUserQuestion on one of them.
    sess({
      name: 'ves-shared',
      summary: 'Shared session',
      owner: RILEY,
      phase: 'Running',
      createdAt: iso(5000),
      lastActive: iso(2),
      chats: {
        'chat-lounge-quickq': { activity: 'busy', activitySince: iso(2) },
        'chat-lounge-rename': {
          activity: 'waiting',
          activitySince: iso(8),
          waitingReason: 'Which casing do you want for the new env var?',
        },
      },
      pendingQuestions: [
        {
          id: 'pq-1',
          chatId: 'chat-lounge-rename',
          questions: [
            {
              question: 'Which casing for the new env var?',
              header: 'Env var',
              options: [
                { label: 'POSEIDON_MAX_BUDGET', description: 'Screaming snake, matches the rest' },
                { label: 'poseidonMaxBudget', description: 'camelCase' },
              ],
            },
          ],
        },
      ],
    }),
    sess({
      name: 'ves-backend-conventions',
      summary: 'Service conventions: errors, logs, layout',
      owner: RILEY,
      phase: 'Sleeping',
      createdAt: iso(90),
      lastActive: iso(1),
      pendingQuestions: [CONVENTIONS_QUESTION],
    }),
    // A chat marked done whose agent still asks something: the ask outranks done.
    sess({
      name: 'ves-pricing-question',
      summary: 'What does the relevance weight actually do?',
      owner: RILEY,
      phase: 'Sleeping',
      createdAt: iso(80),
      lastActive: iso(30),
      pendingQuestions: [
        {
          id: 'pq-pricing',
          questions: [
            {
              question: 'Should I also compare it against last quarter?',
              header: 'Scope',
              options: [{ label: 'Yes' }, { label: 'No' }],
            },
          ],
        },
      ],
    }),
    // A chat whose open PR waits on review: the sidebar's Waiting section.
    sess({
      name: 'ves-trace-review',
      summary: 'Add request tracing to the worker',
      owner: RILEY,
      phase: 'Sleeping',
      createdAt: iso(720),
      lastActive: iso(120),
      prs: [pr('example-org/example-worker', 425, 'open')],
    }),
    sess({ name: 'ves-otel-cleanup', summary: 'Clean up unused OpenTelemetry spans', owner: RILEY, phase: 'Sleeping', createdAt: iso(1400), lastActive: iso(780) }),
    sess({ name: 'ves-platform-prod', summary: 'Promote the platform service to production', owner: RILEY, phase: 'Sleeping', createdAt: iso(800), lastActive: iso(200) }),
    // An approved split: the flagship plus one fleet chat per repo.
    sess({
      name: 'ves-multi-currency',
      summary: 'Multi-currency checkout across four repos',
      prompt: 'add multi-currency checkout: api, worker, web and infra',
      owner: RILEY,
      phase: 'Running',
      workState: 'building',
      createdAt: iso(3 * 24 * 60),
      lastActive: iso(3),
      split: { status: 'approved', decidedBy: RILEY, decidedAt: iso(3 * 24 * 60 - 30) },
    }),
    ...FLEET_REPOS.map((repo, i) =>
      sess({
        name: `ves-mc-${repo.replace(/^example-/, '')}`,
        parentRef: 'ves-multi-currency',
        summary: repo,
        owner: RILEY,
        phase: i < 2 ? 'Running' : 'Sleeping',
        workState: 'building',
        createdAt: iso(3 * 24 * 60 - 40),
        lastActive: iso(10 + i * 30),
      }),
    ),
    // A plain chat stopped by a usage limit: no children.
    sess({
      name: 'ves-parquet-export',
      summary: 'Parquet export for order history',
      prompt: 'add a parquet export for order history',
      owner: RILEY,
      phase: 'Running',
      own: { limit: 'rate_limit' },
      workState: 'building',
      createdAt: iso(30 * 60),
      lastActive: iso(12),
    }),
    // Two pure drafts (no vessel yet) sitting in the Draft column.
    draft({ itemId: 'item-rate-limit', summary: 'Rate-limit the chat webhook', owner: RILEY, priority: 0 }),
    draft({ itemId: 'item-audit-log', summary: 'Audit log for credential changes', owner: MONA, priority: 1 }),
    draft({ itemId: 'item-slack-notify', summary: 'Slack notification on PR merge', owner: THEO, priority: 2 }),
  ]

  const chats: MockChat[] = [
    {
      ...chat({ session: 'ves-multi-currency', source: 'dashboard' }),
      title: 'Multi-currency checkout across four repos',
      lastActive: iso(3),
    },
    ...FLEET_REPOS.map((repo) => ({
      ...chat({ session: `ves-mc-${repo.replace(/^example-/, '')}`, source: 'dashboard' }),
      title: repo,
      parentChatId: chatIdFor('ves-multi-currency'),
    })),
    // Finished fleet vessels: the sidebar folds them into the flagship's Done folder.
    ...['Currency codes table', 'FX rate fetcher', 'Price rounding rules', 'Checkout copy'].map((title, i) => ({
      id: `chat-mc-done-${i}`,
      title,
      source: 'dashboard',
      vessel: `ves-mc-done-${i}`,
      parentChatId: chatIdFor('ves-multi-currency'),
      completed: true,
      createdAt: iso(3 * 24 * 60 - 40),
      lastActive: iso(60 * (i + 2)),
    })),
    {
      ...chat({ session: 'ves-parquet-export', source: 'dashboard' }),
      title: 'Parquet export for order history',
      lastActive: iso(12),
    },
    chat({ session: 'ves-budget-cap', source: 'dashboard' }),
    {
      ...chat({ session: 'ves-budget-cap', source: 'dashboard' }),
      id: 'chat-review-quota-412',
      title: 'Review of example/quota#412',
      parentChatId: chatIdFor('ves-budget-cap'),
      inMyList: false,
    },
    // Unread: the agent finished a turn here that the caller hasn't opened since.
    // Also shared with the caller rather than owned by them, so the row shows
    // Mona's avatar alongside the unread treatment.
    chat({ session: 'ves-flaky-tests', source: 'dashboard', unread: true, owner: MONA }),
    chat({ session: 'ves-dark-mode', source: 'dashboard' }),
    // Shared and done: the row's status has to read as finished on someone
    // else's chat too.
    chat({ session: 'ves-export-csv', source: 'dashboard', owner: THEO }),
    // Shared parent + baby chat, both Mona's; the parent with the caller only as a viewer.
    { ...chat({ session: 'ves-settlement-audit', source: 'dashboard', owner: MONA }), viewOnly: true },
    {
      ...chat({ session: 'ves-settlement-ledger', source: 'dashboard', owner: MONA }),
      parentChatId: chatIdFor('ves-settlement-audit'),
    },
    chat({ session: 'ves-oauth-refresh', source: 'github' }),
    { ...chat({ session: 'ves-search-rewrite', source: 'dashboard' }), visibility: 'org' },
    chat({ session: 'ves-latency-dash', source: 'dashboard' }),
    chat({ session: 'ves-ranker-latency', source: 'dashboard' }),
    chat({ session: 'ves-backend-conventions', source: 'dashboard', unread: true }),
    // Extra chats sharing one vessel, each addressed by its own sessionKey.
    {
      id: 'chat-lounge-quickq',
      title: 'Quick question about retries',
      source: 'dashboard',
      vessel: 'ves-shared',
      sessionKey: 'chat-quick-q',
      createdAt: iso(30),
      lastActive: iso(2),
    },
    {
      id: 'chat-lounge-rename',
      title: 'Rename the budget env var',
      source: 'dashboard',
      vessel: 'ves-shared',
      sessionKey: 'chat-rename',
      unread: true,
      createdAt: iso(20),
      lastActive: iso(8),
    },
    // The caller's own fork, running on Mona's vessel: Mona opens it as the vessel's owner.
    {
      id: 'chat-flaky-clock',
      title: 'Inject a clock into proration',
      source: 'dashboard',
      vessel: 'ves-flaky-tests',
      sessionKey: 'chat-flaky-clock',
      parentChatId: chatIdFor('ves-flaky-tests'),
      createdAt: iso(40),
      lastActive: iso(30),
    },
    {
      ...chat({ session: 'ves-trace-review', source: 'dashboard' }),
      lastActive: iso(120),
    },
    { ...chat({ session: 'ves-otel-cleanup', source: 'dashboard' }), lastActive: iso(780) },
    { ...chat({ session: 'ves-platform-prod', source: 'dashboard' }), lastActive: iso(200) },
    // Conversations on the chat's own open/done axis: the
    // first sits in the sidebar's Open-chats section, the second has been closed
    // and rejoins its day bucket with a check instead of a status dot.
    {
      id: 'chat-conversion-drift',
      title: 'Checkout conversion drift, week over week',
      source: 'dashboard',
      vessel: 'ves-conversion-drift',
      createdAt: iso(70),
      lastActive: iso(6),
    },
    // Deleted from the dashboard, which tore its vessel down: the list hides it, a link still opens it.
    {
      ...chat({ session: 'ves-codeword', source: 'dashboard' }),
      title: 'Remember the codeword',
      archived: true,
      lastActive: iso(25),
    },
    // Retention deleted its vessel: no session answers, and the transcripts module offers a restore.
    {
      ...chat({ session: 'ves-payout-cron', source: 'dashboard' }),
      title: 'Move the payout cron onto KEDA',
      createdAt: iso(60 * 24 * 18),
      lastActive: iso(60 * 24 * 15),
    },
    {
      id: 'chat-flaky-e2e',
      title: 'Flaky checkout E2E on CI',
      source: 'dashboard',
      vessel: 'ves-flaky-e2e',
      snoozedUntil: iso(-180),
      createdAt: iso(200),
      lastActive: iso(40),
    },
    {
      id: 'chat-pricing-question',
      title: 'What does the relevance weight actually do?',
      source: 'dashboard',
      vessel: 'ves-pricing-question',
      completed: true,
      createdAt: iso(80),
      lastActive: iso(30),
    },
  ]

  const messages: Record<string, Message[]> = {
    [chatIdFor('ves-multi-currency')]: [
      msg('user', 'add multi-currency checkout: api, worker, web and infra', 0, iso(3 * 24 * 60)),
      msg(
        'assistant',
        'Split it into one chat per repo: api stores prices per currency, worker converts at settlement, web shows the shopper their currency, infra adds the rates cache. Four were small enough to finish first and are done.',
        1,
        iso(3 * 24 * 60 - 25),
      ),
      msg('assistant', 'The api PR merged and the worker chat is on its PR now. The web chat waits for the api change to deploy.', 2, iso(3)),
    ],
    [chatIdFor('ves-parquet-export')]: [
      msg('user', 'add a parquet export for order history: backend endpoint, SDK method, a download button in the app', 0, iso(30 * 60)),
      msg('assistant', 'Plan: the streaming change, then the export endpoint, then the SDK and the app button, then an end-to-end check. I write every PR in this chat.', 1, iso(30 * 60 - 5)),
      msg('assistant', 'The export endpoint merged. The SDK and app PRs are next.', 2, iso(12)),
    ],
    [chatIdFor('ves-codeword')]: [
      msg('user', 'Remember this: the secret codeword is ZEBRA-7731.', 0, iso(27)),
      msg('assistant', 'Got it — ZEBRA-7731.', 1, iso(26)),
    ],
    [chatIdFor('ves-payout-cron')]: [
      msg('user', 'move the payout cron onto a KEDA ScaledJob', 0, iso(60 * 24 * 15 + 20)),
      msg('assistant', 'Done: the ScaledJob triggers on the payouts queue depth, and the old CronJob is gone. PR #861 is up.', 1, iso(60 * 24 * 15)),
    ],
    ['chat-review-quota-412']: [
      msg('user', 'Answer one review thread on example/quota#412 in this unlisted fork of the chat.\n\n@riley commented at quota/config.go:16: Why 5000 and not 10000?', 0, iso(41)),
      msg('assistant', 'Answered in the thread: every run last month stayed under 4,200 units, so 5000 covers them with room.', 1, iso(40)),
    ],
    [chatIdFor('ves-budget-cap')]: [
      msg('user', 'fix the quota budget cap, it tops out too low', 0, iso(40)),
      {
        ...msg('assistant', "Found it — `MaxBudget` is hard-capped at 1000 in `quota/config.go`. I'll raise it to 5000 and add a test. Opening a PR now.", 1, iso(38)),
        usage: { input: 1200, output: 2400, cacheRead: 38_000, cacheCreation: 9_800 },
      },
      {
        ...msg('assistant', 'PR #412 is up against `example/quota`. Running the test suite next.', 2, iso(2)),
        usage: { input: 900, output: 5100, cacheRead: 121_000, cacheCreation: 6_500 },
      },
      // A slash command sent from the composer and what it printed back: the
      // command is the sender's own turn, its output a system note the
      // transcript renders as a monospace block.
      msg('user', '/context', 3, iso(1)),
      msg(
        'system',
        [
          'Context Usage',
          '',
          'Model: claude-opus-5',
          'Tokens: 128.4k/1m (13%)',
          '',
          'System prompt      7.5k tokens   0.8%',
          'System tools        30k tokens   3.0%',
          'Skills             2.6k tokens   0.3%',
          'Messages          88.3k tokens   8.8%',
          'Free space        838.6k        83.9%',
        ].join('\n'),
        4,
        iso(1),
      ),
    ],
    [chatIdFor('ves-flaky-tests')]: [
      msg('user', 'the billing integration tests are flaky, make them deterministic', 0, iso(180)),
      msg('assistant', "Three tests read the real clock. Two only did so in their fixtures, so they now take a fake clock and pass 200 runs in a row. `TestProration_MidCycle` is different: the proration service itself calls `time.Now()`, so the test can only be fixed by giving the service a clock.", 1, iso(20)),
      msg('assistant', 'Should I inject a clock into the proration service in this PR (it touches billing code), or land the two test fixes now and do the clock as a follow-up?', 2, iso(12)),
    ],
    [chatIdFor('ves-dark-mode')]: [
      msg('user', 'settings page ignores the dark theme, here are the broken cards', 0, iso(1440), [
        img('mock-shot-1', 'light-card.png'),
        img('mock-shot-2', 'dark-card.png'),
        img('mock-shot-3', 'toggle.png'),
      ]),
      msg('assistant', 'The settings panel hardcoded `bg-white`. Swapped it for the themed `bg-surface` token across all six cards. PR #77 is up.', 1, iso(300)),
      msg('user', 'looks good, one more — the header still flashes white', 2, iso(280), [img('mock-shot-4', 'header-flash.png')]),
      { ...msg('user', 'I am moving the theme tokens into the shared package. Are you still on `bg-surface`, or did you add tokens of your own?', 3, iso(200)), origin: 'peer', sender: 'ves-oauth-refresh' },
      msg(
        'assistant',
        'Every card before and after: [Settings in dark mode](/dump/riley@example.com/dark-mode/index.html "Poseidon visualization"). The token audit is in [tokens.csv](/dump/riley@example.com/dark-mode/tokens.csv).',
        4,
        iso(150),
      ),
    ],
    [chatIdFor('ves-export-csv')]: [
      msg('user', 'add a CSV export button to the order ledger', 0, iso(2880)),
      msg('assistant', 'Done — streaming CSV endpoint + a download button. PR #1150 is up.', 1, iso(120)),
      { ...msg('user', '[example-web#1150](https://github.com/example-org/example-web/pull/1150) was marked ready for review', 2, iso(110)), origin: 'vcs' },
      { ...msg('user', '@mona approved [example-web#1150](https://github.com/example-org/example-web/pull/1150)\n> looks good', 3, iso(100)), origin: 'vcs' },
      { ...msg('user', '🎉 [example-web#1150](https://github.com/example-org/example-web/pull/1150) was merged — every PR has landed, so this is now done', 4, iso(95)), origin: 'vcs' },
      { ...msg('user', 'Also let the export filter by date range.', 5, iso(90)), origin: 'mcp', sender: 'Claude Code (poseidon)' },
    ],
    [chatIdFor('ves-oauth-refresh')]: [
      msg('user', 'tokens expire mid-session, refresh them proactively', 0, iso(220)),
      msg('assistant', "Started on a refresh goroutine, but the pod crashed pulling the image — looks like an auth error on the registry.", 1, iso(95)),
    ],
    [chatIdFor('ves-search-rewrite')]: [
      msg('user', 'migrate search off the legacy index onto the new one', 0, iso(60)),
      msg('assistant', "This is big enough to split. I've parked a 3-subtask decomposition for your approval — check the proposal panel.", 1, iso(20)),
    ],
    [chatIdFor('ves-latency-dash')]: [
      msg('user', 'build a dashboard panel for p99 query latency', 0, iso(75)),
      msg('assistant', 'Pulling the existing dashboard JSON to match the panel style…', 1, iso(1)),
    ],
    [chatIdFor('ves-ranker-latency')]: [
      msg('user', 'profile the recommendation ranker and cut p95 latency', 0, iso(35)),
      msg('assistant', 'Profiled it — 80% of p95 sat in the per-item score recompute. Batched the per-item pass; the load test now reads 210ms → 74ms. PR is up against `example/recommender`.', 1, iso(4)),
    ],
    'chat-lounge-quickq': [
      msg('user', 'does the retry backoff jitter, or is it fixed?', 0, iso(30)),
      msg('assistant', 'Computing — checking the retry helper…', 1, iso(2)),
    ],
    'chat-lounge-rename': [
      msg('user', "let's rename the budget env var, it's confusing", 0, iso(20)),
      msg('assistant', 'Which casing do you want for the new env var?', 1, iso(8)),
    ],
    'chat-cli-import': [
      msg('user', 'can poseidon pick up GitHub review comments?', 0, iso(600)),
      msg('assistant', 'Yes — posted reviews get appended to the vessel’s prompt queue and drained into its session.', 1, iso(540)),
    ],
  }
  // An agent's pack proposal waiting on its person (mock/server.ts serves its revision).
  const capChat = messages[chatIdFor('ves-budget-cap')]
  capChat.push({
    ...msg('system', 'Proposed a change to `user/riley` (proposal 12): add Sentry MCP server\n\n`mcp/sentry.yaml`', capChat.length, iso(1)),
    origin: 'action',
    action: { kind: 'pack.propose', pack: 'user/riley', rev: 12 },
  })
  capChat.push({
    ...msg('system', 'Proposed a change to `org/example` (proposal 41): add release-notes skill\n\n`skills/release-notes/SKILL.md`', capChat.length, iso(1)),
    origin: 'action',
    action: { kind: 'pack.propose', pack: 'org/example', rev: 41 },
  })
  // A turn the harness ended on a usage limit, with the note naming the token that ran out.
  const limitChat = messages[chatIdFor('ves-parquet-export')]
  limitChat.push(
    msg('assistant', "You've hit your individual spend limit · your 5-hour limit resets 4:20pm (UTC)", limitChat.length, iso(1)),
    {
      ...msg(
        'system',
        'Usage limit reached on the Claude credential **max personal**. Wait for the reset, or add an API key under Settings › API keys and switch to it in Context › Logins.',
        limitChat.length + 1,
        iso(1),
      ),
      origin: 'action',
      action: { kind: 'claude.limit', url: '/settings/api-keys', label: 'Claude tokens' },
    },
  )

  return {
    user: { sub: 'mock-riley', ...RILEY },
    users: [RILEY, MONA, THEO, JIN, PERSEPHONE],
    shares: {
      [chatIdFor('ves-budget-cap')]: [
        { ...THEO, role: 'collaborator', via: 'share', sharedBy: RILEY, sharedAt: iso(2 * 1440) },
        { ...JIN, role: 'viewer', via: 'share', sharedBy: RILEY, sharedAt: iso(180) },
      ],
      [chatIdFor('ves-flaky-tests')]: [
        { ...RILEY, role: 'collaborator', via: 'share', sharedBy: MONA, sharedAt: iso(1440) },
        { ...JIN, role: 'viewer', via: 'share', sharedBy: MONA, sharedAt: iso(600) },
      ],
      // A channel thread: Jin posted there, which is what lets him edit.
      [chatIdFor('ves-oauth-refresh')]: [{ ...JIN, role: 'collaborator', via: 'posted', sharedAt: iso(90) }],
      [chatIdFor('ves-otel-cleanup')]: [
        { ...PERSEPHONE, role: 'viewer', via: 'share', sharedBy: RILEY, sharedAt: iso(30) },
        { ...MONA, role: 'collaborator', via: 'share', sharedBy: RILEY, sharedAt: iso(300) },
        { ...THEO, role: 'viewer', via: 'share', sharedBy: RILEY, sharedAt: iso(900) },
        { ...JIN, role: 'viewer', via: 'share', sharedBy: RILEY, sharedAt: iso(1200) },
      ],
      'chat-lounge-rename': [{ ...MONA, role: 'collaborator', via: 'share', sharedBy: RILEY, sharedAt: iso(20) }],
    },
    // ves-trace-review had an editor once and nobody since.
    sharedVessels: ['ves-budget-cap', 'ves-otel-cleanup', 'ves-shared', 'ves-trace-review'],
    sessions,
    chats,
    messages,
    runs: seedRuns(),
    credentials: {
      hasClaude: true,
      hasGitHub: true,
      claudeMode: 'oauth',
      githubLogin: 'riley-dev',
      // The App-connected shape, so mock renders Connect/Reconnect rather
      // than only the paste box.
      githubSource: 'oauth',
      githubAppAvailable: true,
      claudeTokens: [
        { id: 'tok_mock01', label: 'Max plan', default: true, mode: 'oauth' },
        { id: 'tok_mock02', label: 'Team API key', mode: 'api-key' },
        { id: 'tok_mock03', label: 'Pro plan', mode: 'oauth' },
      ],
      claudeUsage: {
        tok_mock01: {
          fiveHour: { usedPercentage: 71, resetsAt: new Date(Date.now() + 2.3 * 3600e3).toISOString() },
          sevenDay: { usedPercentage: 32, resetsAt: new Date(Date.now() + 3.5 * 86400e3).toISOString() },
          observedAt: new Date(Date.now() - 3 * 60e3).toISOString(),
        },
        tok_mock03: {
          fiveHour: { usedPercentage: 4, resetsAt: new Date(Date.now() + 4 * 3600e3).toISOString() },
          sevenDay: { usedPercentage: 93, resetsAt: new Date(Date.now() + 86400e3).toISOString() },
          observedAt: new Date(Date.now() - 2 * 3600e3).toISOString(),
        },
      },
      hasOpenRouter: true,
    },
    seq: 1000,
    outage: false,
    dismissedDraftPrs: [],
    openRouterModels: [
      { id: 'anthropic/claude-opus-5', name: 'Claude Opus 5', contextLength: 200000, promptPrice: 15, completionPrice: 75, free: false },
      { id: 'anthropic/claude-sonnet-5', name: 'Claude Sonnet 5', contextLength: 200000, promptPrice: 3, completionPrice: 15, free: false },
      { id: 'anthropic/claude-haiku-4.5', name: 'Claude Haiku 4.5', contextLength: 200000, promptPrice: 0.8, completionPrice: 4, free: false },
      { id: 'x-ai/grok-4.6', name: 'Grok 4.6', contextLength: 256000, promptPrice: 3, completionPrice: 15, free: false },
      { id: 'z-ai/glm-5.3-flash', name: 'GLM 5.3 Flash', contextLength: 200000, promptPrice: 0.4, completionPrice: 1.6, free: false },
      { id: 'z-ai/glm-5.3', name: 'GLM 5.3', contextLength: 200000, promptPrice: 1, completionPrice: 4, free: false },
      { id: 'deepseek/deepseek-v5', name: 'DeepSeek V5', contextLength: 128000, promptPrice: 0.3, completionPrice: 1.2, free: false },
      { id: 'qwen/qwen4-max', name: 'Qwen4 Max', contextLength: 131072, promptPrice: 0.6, completionPrice: 2.4, free: false },
      { id: 'mistralai/mistral-large-3', name: 'Mistral Large 3', contextLength: 128000, promptPrice: 2, completionPrice: 6, free: false },
      { id: 'meta-llama/llama-4.5-405b', name: 'Llama 4.5 405B', contextLength: 128000, promptPrice: 0.9, completionPrice: 0.9, free: false },
    ],
  }
}

// chatIdFor derives the deterministic chat id used for a dedicated session, so
// the seeded messages map lines up with the seeded chats.
export function chatIdFor(sessionName: string): string {
  return `chat-${sessionName}`
}

// own is the live state of the vessel's own chat, keyed into chats by its id.
export function sess(
  o: Partial<MockSession> & { name: string; phase: Phase; owner: { email: string; name: string }; createdAt: string; own?: ChatLiveState },
): MockSession {
  const { owner, own, ...rest } = o
  const chat = chatIdFor(o.name)
  return {
    chat,
    ...(own ? { chats: { [chat]: own } } : {}),
    ...(o.pendingQuestions ? { pendingQuestions: o.pendingQuestions.map((q) => (q.chatId ? q : { ...q, chatId: chat })) } : {}),
    ready: o.phase === 'Running',
    mode: 'cli',
    harness: 'claude',
    model: 'claude-opus-5-5',
    agentMode: 'build',
    idleTimeoutMinutes: 60,
    startTime: o.createdAt,
    ownerName: owner.name,
    ownerEmail: owner.email,
    url: o.phase === 'Running' ? `https://${o.name}.poseidon.local/` : undefined,
    ...rest,
  }
}

function draft(o: { itemId: string; summary: string; owner: { email: string; name: string }; priority: number }): MockSession {
  return {
    // A vessel-less draft serializes with an empty name, so only itemId is unique.
    name: '',
    itemId: o.itemId,
    draft: true,
    summary: o.summary,
    workState: 'todo',
    phase: 'Sleeping',
    ready: false,
    mode: '',
    ownerName: o.owner.name,
    ownerEmail: o.owner.email,
    priority: o.priority,
    createdAt: iso(50),
    lastActive: iso(50),
  }
}

// owner marks the chat as shared *with* the caller: the gateway exposes
// ownerEmail only to non-owners, so its presence is what makes a row someone
// else's chat.
function chat(o: { session: string; source: string; unread?: boolean; owner?: { email: string } }): MockChat {
  return {
    id: chatIdFor(o.session),
    source: o.source,
    vessel: o.session,
    createdAt: iso(60),
    lastActive: iso(5),
    // Every row the gateway's list returns is in the caller's feed by
    // construction, so a shared row reads as listed and offers to be removed
    // rather than added.
    inMyList: true,
    ...(o.unread ? { unread: true } : {}),
    ...(o.owner ? { ownerEmail: o.owner.email } : {}),
  }
}

function pr(repo: string, number: number, state: string): PR {
  return { repo, number, state, url: `https://github.com/${repo}/pull/${number}` }
}

export function msg(role: Message['role'], text: string, seq: number, createdAt: string, images?: MessageImageRef[]): Message {
  return { role, text, seq, createdAt, ...(images ? { images } : {}) }
}

// A handful of fake attachment refs; the mock server renders deterministic
// placeholder SVGs for these ids so the transcript lightbox can be exercised.
function img(id: string, filename: string): MessageImageRef {
  return { id, filename, mime: 'image/svg+xml' }
}

// seedRuns covers what the Runs tab renders differently: a proposal the caller
// owns (waiting on them), one a teammate owns (reviewable, but not theirs), a
// proposal from a multi-chat vessel — whose link back to the context has to
// follow the sessionKey, not the vessel name — and decided/executed rows for the
// audit feed.
function seedRuns(): Loose[] {
  const script = [
    '#!/usr/bin/env bash',
    'set -euo pipefail',
    '',
    '# Republishes the pipeline DLQ backlog from a failed batch.',
    'echo "scope: ${POSEIDON_RUN_SCOPE_RABBITMQ_WRITE:-<unset>}"',
    'rabbitmqadmin publish routing_key=pipeline.retry payload="$(cat /data/dlq.json)"',
  ].join('\n')
  const base = {
    args: [],
    sha256: '62537059d1b7afda5829cff8a4ac323dcd99b0aa8c1cd8541ddf040216292c3e',
    maxRuns: 1,
    runsUsed: 0,
    timeoutSeconds: 900,
    runnable: false,
    lineCount: script.split('\n').length,
    script,
  }
  const apiRunScript = [
    '#!/usr/bin/env bash',
    'set -euo pipefail',
    'TOKEN=${ACME_ACCESS_TOKEN:?}',
    'API=${ACME_API_URL:-https://api.example.com}',
    'curl -fsS -X POST -H "Authorization: Bearer $TOKEN" "$API/jobs/job_a/pause"',
  ].join('\n')
  const sqlScript = [
    '#!/usr/bin/env bash',
    'set -euo pipefail',
    'psql "dbname=prod/main-db/orders" -v ON_ERROR_STOP=1 <<SQL',
    "UPDATE public.jobs SET state = 'failed' WHERE id IN ('job_a', 'job_b', 'job_c') AND updated_at < now() - interval '7 days';",
    "SELECT id, email FROM public.customers WHERE id IN (SELECT customer_id FROM public.jobs WHERE id IN ('job_a', 'job_b', 'job_c'));",
    'SQL',
  ].join('\n')
  return [
    {
      ...base,
      script: sqlScript,
      lineCount: sqlScript.split('\n').length,
      id: 11,
      vesselName: 'ves-budget-cap',
      authorEmail: RILEY.email,
      authorName: RILEY.name,
      slug: 'fail-stuck-jobs',
      intent: 'Set state=failed on 3 jobs stuck for more than 7 days (job_a, job_b, job_c)',
      blastRadius: '3 rows of public.jobs in prod/main-db/orders; reads their customers',
      capabilities: ['acme:write->postgres:write', 'acme:write->gcs:read'],
      accessGrants: [
        { kind: 'postgres', spec: { identifier: 'main-db/orders/public/customers', actions: ['read'] }, meta: { estimatedRows: 48210 } },
        { kind: 'postgres', spec: { identifier: 'main-db/orders/public/jobs', actions: ['modify', 'read'] }, meta: { estimatedRows: 1204311 } },
        { kind: 'gcs', spec: { identifier: 'example-exports/jobs/', actions: ['read'] } },
      ],
      accessGrantViews: [
        { kind: 'postgres', action: 'read', target: 'main-db/orders/public/customers', severity: 'read', metricLabel: '≈ rows', metricValue: '48.2k', footnote: 'Anything else is denied by the database.' },
        { kind: 'postgres', action: 'modify (+read)', target: 'main-db/orders/public/jobs', severity: 'write', metricLabel: '≈ rows', metricValue: '1.2M', footnote: 'Anything else is denied by the database.' },
        { kind: 'gcs', action: 'read', target: 'example-exports/jobs/', severity: 'read', metricLabel: '≈ objects', metricValue: '—', metricTitle: 'No estimate from the provider', footnote: 'Anything else is denied by the bucket.' },
      ],
      dryRunOutput: 'UPDATE would touch 3 rows (job_a, job_b, job_c)',
      status: 'proposed',
      createdAt: iso(2),
    },
    {
      ...base,
      script: apiRunScript,
      lineCount: apiRunScript.split('\n').length,
      id: 10,
      vesselName: 'ves-budget-cap',
      authorEmail: RILEY.email,
      authorName: RILEY.name,
      slug: 'pause-stuck-jobs',
      intent: "Pause the customer's 3 stuck jobs and mark their pipeline runs for retry",
      blastRadius: 'pauses job_a, job_b, job_c in org_acme; updates 3 rows in pipeline.runs',
      capabilities: [
        'acme:write->job:read',
        'acme:write->job:write',
        'acme:write->platform:viewer',
        'acme:write->platform:admin',
        'postgres:write->pipeline',
      ],
      dryRunOutput: 'job_a Running, job_b Running, job_c Running',
      status: 'proposed',
      createdAt: iso(3),
    },
    {
      ...base,
      script: apiRunScript.replace('api.example.com', 'api.example.net'),
      lineCount: apiRunScript.split('\n').length,
      id: 9,
      vesselName: 'ves-export-csv',
      authorEmail: RILEY.email,
      authorName: RILEY.name,
      slug: 'rotate-test-client',
      intent: 'Top up the TEST org with credits and rotate its demo API client',
      blastRadius: 'TEST only: adds 100 credits to org_demo; deletes and recreates one API client',
      capabilities: [
        'acme-test:write->billing:read',
        'acme-test:write->billing:write',
        'acme-test:write->client:write',
        'acme-test:write->order:read',
        'acme-test:write->catalog:write',
      ],
      status: 'proposed',
      createdAt: iso(8),
    },
    {
      ...base,
      script: apiRunScript,
      lineCount: apiRunScript.split('\n').length,
      id: 8,
      vesselName: 'ves-flaky-tests',
      authorEmail: MONA.email,
      authorName: MONA.name,
      intent: 'Resume the 2 jobs paused during the identity deploy',
      blastRadius: 'resumes job_x and job_y in the session owner org',
      capabilities: ['acme:write->job:read', 'acme:write->job:write'],
      status: 'succeeded',
      approverEmail: RILEY.email,
      approvedAt: iso(200),
      exitCode: 0,
      runsUsed: 1,
      startedAt: iso(199),
      finishedAt: iso(198),
      createdAt: iso(205),
    },
    {
      ...base,
      id: 7,
      vesselName: 'ves-budget-cap',
      authorEmail: RILEY.email,
      authorName: RILEY.name,
      slug: 'replay-dlq-failed-batch',
      intent: 'Replay 812 pipeline runs dead-lettered by a failed batch',
      blastRadius: 'republishes <= 812 messages to pipeline.retry; no other queue touched',
      capabilities: ['rabbitmq:write'],
      dryRunOutput: 'matched 806 replayable / 6 missing orderId',
      status: 'proposed',
      createdAt: iso(12),
    },
    {
      ...base,
      id: 6,
      vesselName: 'ves-shared',
      // A vessel hosting several chats: the context link must resolve through
      // this key, or it lands on whichever chat the vessel name happens to match.
      sessionKey: 'chat-rename',
      authorEmail: MONA.email,
      authorName: MONA.name,
      slug: 'bump-keda-target',
      intent: 'Bump the worker-service KEDA target to 40 for the launch window',
      blastRadius: 'patches one ScaledObject; reverts by setting 25 back',
      capabilities: ['k8s:rollout'],
      status: 'proposed',
      createdAt: iso(90),
    },
    {
      ...base,
      id: 5,
      vesselName: 'ves-export-csv',
      authorEmail: THEO.email,
      authorName: THEO.name,
      intent: 'Insert the 12 missing billing.billing_events rows for demo org',
      blastRadius: 'INSERTs exactly 12 rows; no UPDATE, no DELETE',
      capabilities: ['acme:write->postgres:write'],
      accessGrants: [
        { kind: 'postgres', spec: { identifier: 'main-db/billing/billing/billing_events', actions: ['append'] }, meta: { estimatedRows: 3120 } },
      ],
      accessGrantViews: [
        { kind: 'postgres', action: 'append', target: 'main-db/billing/billing/billing_events', severity: 'write', metricLabel: '≈ rows', metricValue: '3.1k', footnote: 'Anything else is denied by the database.' },
      ],
      status: 'succeeded',
      approverEmail: RILEY.email,
      approvedAt: iso(300),
      exitCode: 0,
      runsUsed: 1,
      startedAt: iso(299),
      finishedAt: iso(298),
      createdAt: iso(305),
    },
    {
      ...base,
      id: 4,
      vesselName: 'ves-flaky-tests',
      authorEmail: RILEY.email,
      authorName: RILEY.name,
      intent: 'Prove the write-run loop with a read-only feature-flag readback',
      blastRadius: 'writes nothing — reads one feature-flag row',
      capabilities: ['noop'],
      status: 'rejected',
      approverEmail: JIN.email,
      rejectReason: 'the readback already exists in the session log; no run needed',
      createdAt: iso(4300),
    },
  ]
}

