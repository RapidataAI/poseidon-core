// TypeScript mirror of the gateway's JSON API shapes (gateway/internal/web/*.go).
// Optional fields match Go `omitempty`; pointers map to `T | null`.

export type SessionMode = 'cli' | ''
export type AgentMode = 'build' | 'plan'
export type Phase = 'Running' | 'Sleeping' | 'Failed'
export type WorkState = 'todo' | 'building' | 'review' | 'done'
export type Activity = 'busy' | 'idle' | 'waiting'

export interface PR {
  repo: string
  number: number
  state?: string // open | merged | closed
  draft?: boolean
  url?: string
}

export interface Subtask {
  repo?: string
  goal: string
  seedPrompt?: string
  model?: string
  provider?: string
  harness?: string
  effort?: '' | 'low' | 'medium' | 'high' | 'xhigh' | 'max' | 'ultracode'
  machine?: string
  detached?: boolean
}

export interface Proposal {
  subtasks: Subtask[]
  requestedAt?: string
  autoBudget?: { used: number; limit: number }
}

export interface SplitDecision {
  status: 'approved' | 'rejected'
  auto?: boolean
  decidedBy?: UserSummary
  decidedAt?: string
}

// One chat's live turn state on its vessel (Session.chats). An absent entry is an idle chat with no overrides.
export interface ChatLiveState {
  activity?: Activity
  activitySince?: string
  // Liveness heartbeat used by isWorking's stale check rather than activitySince.
  lastActive?: string
  subagents?: number
  backgroundTasks?: number
  waitingReason?: string
  waitingKind?: string // 'plan' for ExitPlanMode review, empty for plain question
  // The whole prompt the operator gave up delivering; absent on the summary view.
  undelivered?: string
  limit?: string
  // When Poseidon continues the chat after its usage limit resets.
  limitResumeAt?: string
  lastTurnReason?: string
  // Present-but-'' is an explicit reset to the launch default.
  model?: string
  effort?: string
}

export interface QuestionOption {
  label: string
  description?: string
  preview?: string
}

export interface Question {
  question: string
  header?: string
  multiSelect?: boolean
  options?: QuestionOption[]
}

export interface PendingQuestion {
  id: string
  // The chat that asked.
  chatId?: string
  questions: Question[]
  // Relayed off a TUI dialog: only its options can be selected, no free-text answer.
  dialog?: boolean
}

export interface MachineOption {
  name: string
  label: string
  switchable: boolean
}

// One window of a login's allowance, as its module measures it (gateway moduleapi.UsageWindow).
export interface UsageWindow {
  label: string
  // Fraction spent, 0 to 1.
  used: number
  resetsAt?: string
  observedAt?: string
}

// One agent login a session's vessel mounts (gateway moduleapi.Login).
export interface Login {
  module: string
  provider: string
  account: string
  tokenId?: string
  mode?: string
  // The login the session's own harness and model spend.
  main: boolean
  usage?: UsageWindow[]
}

export interface Session {
  name: string
  phase: Phase
  machine?: string
  lastOOMKill?: string
  // Why the pod failed while phase is Failed, e.g. "Evicted: memory".
  failureReason?: string
  ready: boolean
  url?: string
  prompt?: string
  summary?: string
  mode: SessionMode
  model?: string
  effort?: '' | 'low' | 'medium' | 'high' | 'xhigh' | 'max' | 'ultracode'
  provider?: string
  // Empty is unknown; resolve via sessionHarness().
  harness?: string
  // What the harness's adapter offers its chats; a payload built without the vessel omits it.
  caps?: { fork: boolean; rewind: boolean }
  agentMode?: AgentMode
  startTime?: string
  // Single-session reads only: the agent logins the vessel mounts, main first.
  logins?: Login[]
  // Single-session reads only: the pod still runs on credentials a switch replaced.
  credentialStale?: boolean
  lastActive?: string
  createdAt: string
  ownerId?: string
  ownerName?: string
  ownerEmail?: string
  packs?: SessionPacks
  workState?: WorkState
  itemId?: string
  draft?: boolean
  // The id of the chat that owns this vessel.
  chat?: string
  // Live state per chat id; on the summary view entries carry no waitingReason, model or effort.
  chats?: Record<string, ChatLiveState>
  pendingQuestions?: PendingQuestion[]
  prs?: PR[]
  // The block signature the owner cleared from the Inbox; see blockSignature.
  blockDismissed?: string
  parentRef?: string
  featureRef?: string
  proposal?: Proposal
  split?: SplitDecision
  exposedUrls?: Record<string, string>
  hasChat?: boolean
  idleTimeoutMinutes?: number
  keepWarm?: boolean
  keepWarmUntil?: string
  retainUntil?: string
  storageSizeGi?: number
  needsYou?: boolean
  proposalSize?: { subtasks: number; detached: number }
}

export type SessionSummary = Omit<
  Session,
  'prompt' | 'pendingQuestions' | 'proposal' | 'split' | 'exposedUrls' | 'ownerName' | 'ownerEmail'
> & { needsYou: boolean }

export interface SessionSummaryListResponse {
  items: SessionSummary[]
}

export interface Chat {
  id: string
  title?: string
  preview?: string
  source: string // dashboard | vcs | cli, or a module's chatSources entry
  vessel?: string
  sessionKey?: string
  // Pod behind a chat with empty vessel (a module's imported transcript); terminal/status only, never prompt/delete.
  hostVessel?: string
  // A channel chat its channel lets the dashboard send into, through its host vessel.
  detached?: boolean
  // Set only when the chat's author is not the current user.
  ownerEmail?: string
  viewOnly?: boolean
  visibility?: 'org'
  createdAt: string
  lastActive?: string
  parentChatId?: string
  unread?: boolean
  // Independent of workState so finishing a conversation never creates a Feature.
  completed?: boolean
  archived?: boolean
  workState?: WorkState
  prs?: PR[]
  inMyList?: boolean
  live?: Session
  hostGone?: boolean
  state?: ChatState
  stateReason?: string
  waitingOn?: ChatWaitingOn
  // On a sidebar copy (a row in a section showing chats that live elsewhere): the section holding it.
  home?: string
  // GET /api/chats/{id} only: the other chats on its vessel the reader may open.
  siblings?: { id: string; title: string }[]
}

// GET /api/sidebar: the reader's chats placed by their rules, one tab at a time.
export interface SidebarResponse {
  tab: string
  tabs: SidebarTab[]
  sections: SidebarServerSection[]
  // Sub-chats of the rows in sections, newest first per parent.
  nested: Chat[]
  // Per root, the sub-chats left out; expand=<root> returns them.
  nestedMore?: Record<string, number>
  located?: { chatId: string; rootId: string; section?: string; ancestors?: string[] }
  warnings: string[]
}

export interface SidebarTab {
  id: string
  title: string
  count: number
  asks: number
}

// A section as GET /api/sidebar returns it.
export interface SidebarServerSection {
  id: string
  title: string
  total: number
  more?: boolean
  page: number
  fold?: boolean
  showEmpty?: boolean
  // Its rows live in other sections: each row's home names the one that holds it.
  copies?: boolean
  render?: string
  takenBy?: Record<string, number>
  // A closed group carries its total and no chats.
  groups: { key?: string; label?: string; total?: number; chats: Chat[] }[]
  // For a render section: every chat the renderer lays out; available is false when its module's read failed.
  layout?: { available: boolean; chats: Chat[] }
}

// GET/PUT /api/sidebar/rules: the reader's own rules, the layers under them and what they resolve to.
export interface SidebarRules {
  src: string
  platform: string
  org: string
  warnings: string[]
  stack: { id: string; title: string; tab?: boolean; when?: string; else?: boolean; hide?: boolean; platform?: boolean }[]
  preview?: SidebarResponse
}

export type ChatState = 'you' | 'working' | 'waiting' | 'done' | 'open'

export interface ChatWaitingOn {
  who: string
  what?: string
}

// The chat a turn action is for; without chatId it is the vessel's own chat.
export interface ChatTarget {
  chatId?: string
}

// POST /api/sessions/{name}/chats: chat is the new chat's id (= its sessionKey).
export interface CreatedChatOnVessel {
  name: string
  chat: string
  sessionKey: string
  phase: Phase
  mode: SessionMode
}

export interface ChatSearchResult extends Chat {
  mine?: boolean
  snippet?: string
}

export interface ChatSearchResponse {
  items: ChatSearchResult[]
}

export interface ForkChatResponse {
  id: string
  title: string
  vessel: string
  sessionKey: string
  parentId: string
  messages: number
  fromSeq?: number
}

export interface PromptImage {
  id: string
  filename?: string
  mime?: string
}

export interface MessageImageRef {
  id: string
  filename?: string
  mime?: string
}

export interface MessageUsage {
  input: number
  output: number
  cacheRead: number
  cacheCreation: number
}

export interface Message {
  role: 'user' | 'assistant' | 'system'
  text: string
  images?: MessageImageRef[]
  usage?: MessageUsage
  origin?: 'parent' | 'child' | 'peer' | 'vcs' | 'stakeholder' | 'review' | 'terminal' | 'action' | 'mcp'
  action?: MessageAction
  sender?: string
  senderEmail?: string
  // Dashboard user author on ordinary user turns; empty on relays (which use sender/senderEmail).
  authorEmail?: string
  authorName?: string
  forkable?: boolean
  seq: number
  createdAt?: string
}

export interface PlanItem {
  text: string
  status: 'pending' | 'in_progress' | 'completed'
}

export interface ToolEvent {
  id: number
  at: string
  tool: string
  verb: string
  target?: string
  summary?: string
  result?: string
  outcome?: '' | 'ok' | 'failed'
  additions?: number
  deletions?: number
  plan?: PlanItem[]
  hasDetail?: boolean
  durationMs?: number
}

export interface ToolEventDetail {
  input?: string
  output?: string
  diff?: string[]
}

export interface ToolEventListResponse {
  items: ToolEvent[]
}

export interface MessageAction {
  kind: string
  pack?: string
  rev?: number
  url?: string
  label?: string
  ref?: string
}

export interface MessageListResponse {
  items: Message[]
  hasMore?: boolean
  oldestSeq?: number
  contextBaseline?: number
}

// GET /api/user/credentials: each module adds its declared kinds' status keys by declaration merging.
// eslint-disable-next-line @typescript-eslint/no-empty-object-type -- filled by modules
export interface Credentials {}

// GET /api/shared/credentials: modules add their sharable kinds' status and hint keys by declaration merging.
export interface SharedCredentials {
  setBy?: string
  setAt?: string
  canManage: boolean
}

// A credential kind is a module's moduleapi.CredentialKind.Kind ("openrouter").
export type CredentialKind = string
export type SharedCredentialKind = string

export type PlatformRole = 'none' | 'viewer' | 'member' | 'admin'

export interface User {
  id: string
  sub: string
  email: string
  name: string
  role?: PlatformRole
  // hiddenModules are running modules this person lacks "<id>.view" on: their pages leave the navigation.
  hiddenModules?: string[]
}

// LinkedAccount is one account the signed-in person proved is theirs (GET /api/user/accounts).
export interface LinkedAccount {
  kind: string
  issuer: string
  externalId: string
  label: string
  linkedAt?: string
  signIn?: boolean
}

export interface AvatarOwner {
  email: string
  version: number
}

export interface AvatarOwnerListResponse {
  items: AvatarOwner[]
}

export interface UserSummary {
  id: string
  email: string
  name: string
}

export interface UserListResponse {
  items: UserSummary[]
}

export type ShareRole = 'viewer' | 'collaborator'

// How a person got their role: a share row, or posting in a channel thread (not removable from the dialog).
export type ShareVia = 'share' | 'posted'

export interface ShareRecipient extends UserSummary {
  role: ShareRole
  via: ShareVia
  sharedBy?: UserSummary
  sharedAt?: string
}

// The host vessel as its owner sees it; childVessels counts the other vessels the share tree reaches.
export interface ShareVesselState {
  name: string
  shared: boolean
  childVessels: number
}

export interface ChatShares {
  items: ShareRecipient[]
  visibility: 'private' | 'org'
  vessel?: ShareVesselState | null
  vesselPeople?: UserSummary[]
  // Author only: the live owner of the chat's host vessel when it isn't the author; they open it through the vessel.
  hostOwner?: UserSummary
  // The author owns the host vessel but its state couldn't be read, so `vessel` is null without meaning unshared.
  vesselUnknown?: boolean
  // An unlisted chat whose access comes from this same-author ancestor.
  inheritsFrom?: { id: string; title: string }
}

export interface AccessRequestResponse {
  status: 'requested' | 'granted'
  owner?: UserSummary
}

export interface CreateSessionRequest {
  prompt?: string
  model?: string
  provider?: string
  harness?: string
  effort?: '' | 'low' | 'medium' | 'high' | 'xhigh' | 'max' | 'ultracode'
  machine?: string
  agentMode?: AgentMode
  mode?: SessionMode
  storageSize?: string
  images?: PromptImage[]
}

export interface SessionPacks {
  packs: string[]
  shadows?: { skill: string; winner: string; shadowed: string }[]
  updates?: { pack?: string; change: string; server?: string; from?: number; to?: number }[]
  skills?: { name: string; description: string; argumentHint?: string }[]
}

export interface PackSkill {
  name: string
  description: string
  path: string
  overrides?: string
  overriddenBy?: string
  ignoredFor?: string
}

export interface PackRule {
  name: string
  scoped: boolean
  path: string
  replacedBy?: string
}

export interface PackEntry {
  name: string
  scope: 'platform' | 'org' | 'user'
  skills: PackSkill[]
  rules: PackRule[]
  required: boolean
  on: boolean
  // Newest live store revision (baseRev for edits); 0 means image copy.
  rev: number
  readOnly?: boolean
}

export interface PackRevision {
  pack: string
  rev: number
  parentRev?: number
  state: 'live' | 'proposed' | 'approved' | 'rejected' | 'outdated' | 'withdrawn'
  decidedBy?: string
  decidedAt?: string
  appliedRev?: number
  authorEmail: string
  authorKind: 'human' | 'agent' | 'system'
  vessel?: string
  message: string
  sha256: string
  createdAt: string
}

export interface PackChanges {
  revision: PackRevision
  canDecide?: boolean
  files: { path: string; status: 'added' | 'removed' | 'modified'; before?: string; after?: string; binary?: boolean }[]
}

export interface UserSettings {
  outputStyle: string
  notifyTerminal: boolean
  disableAutoCompact: boolean
  autoCompactWindow: number // tokens; 0 = model default
  progressUpdates: boolean
}

export interface PackFile {
  path: string
  content: string
}

export interface PacksResponse {
  packs: PackEntry[]
  settings: UserSettings
  outputStyles: string[]
}

export interface ModuleSettings {
  id: string
  title: string
  // It did not start: its settings can only be reset.
  failed?: boolean
  settings: ModuleSetting[]
}

export interface ModuleSetting {
  key: string
  label: string
  help?: string
  kind: 'string' | 'bool' | 'int' | 'duration' | 'url' | 'list' | 'json'
  min?: string
  max?: string
  // default, value and saved.value are the text the setting's environment variable would hold.
  default: string
  value: string
  source: 'helm' | 'saved' | 'default'
  saved?: { value: string; invalid?: string; by?: string; at: string }
}

export interface AccessPermission {
  permission: string
  module: string
  title: string
  defaultRole: Exclude<PlatformRole, 'none'>
  scoped: boolean
}

export interface AccessRule {
  permissions: string[]
  resources?: string[]
}

export interface AccessRole {
  name: string
  builtin: boolean
  rules: AccessRule[]
  ready: boolean
  reason: string
}

export interface AccessSubject {
  kind: 'User' | 'Group'
  name: string
}

export interface AccessBinding {
  name: string
  roleRef: string
  subjects: AccessSubject[]
  ready: boolean
  reason: string
}

export interface AccessPerson {
  email: string
  roles: { role: string; source: 'helm' | 'binding'; via: string }[]
  groups: string[]
  groupsAt: string | null
}

export type SecretTarget = 'session' | 'run'

export interface SecretEntry {
  name: string
  layer: string // "org" | "user"
  target?: SecretTarget
  hint: string
  source: 'managed' | 'settings'
  setBy?: string
  setAt?: string
  winning: boolean
}

export interface SecretsResponse {
  secrets: SecretEntry[]
  writable: string[]
}

export type InboxKind = string

export interface InboxItem {
  kind: InboxKind
  title?: string
  vessel?: string
  repo?: string
  number?: number
  url?: string
  reason?: string
  author?: string
  authorId?: string
  updatedAt?: string
  sessionKey?: string
  chatId?: string
  pack?: string
  rev?: number
}

// Absent key = module off; present key may be null.
export type InboxBuckets = Partial<Record<string, InboxItem[] | null>>

export interface NavigationBadge {
  count?: number
  highlight?: boolean
  available: boolean
}

export interface NavigationResponse {
  tabs: Record<string, NavigationBadge>
  generatedAt: string
}

export interface InboxResponse {
  owner: string
  buckets: InboxBuckets
  counts: Record<string, number>
}

export interface AgentProfileSpec {
  skills: string[]
  mcp: string[]
  secrets: string[]
  model: string
  effort: string
  deny: string[]
}

export interface AgentProfile {
  name: string
  module: string
  moduleTitle: string
  pack: string
  rev: number
  web: boolean
  allow: { mcp: string[]; secrets: string[] }
  spec: AgentProfileSpec
  agents: string
  canEdit: boolean
  available: { name: string; pack: string; description: string }[]
  updatedBy?: string
  updatedAt?: string
}

export interface AgentProfilesResponse {
  profiles: AgentProfile[]
  models: string[]
  tools: string[]
  catalog: { mcp: string[]; secrets: string[] }
}

export interface Maintenance {
  on: boolean
  message: string
  endsAt?: string
  changedBy?: string
  changedAt: string
  notice: string
  admin: boolean
}

export interface MaintenanceInput {
  on: boolean
  message: string
  endsAt?: string | null
}

export interface SharedPolicyMCPServer {
  id: string
  title: string
}

export interface SharedPolicyResponse {
  // capabilities are core's own settings in display order; modules' come as moduleCapabilities.
  // Absent from a gateway older than this dashboard.
  capabilities?: SharedPolicyCapability[]
  ceiling: Record<string, boolean>
  defaults: Record<string, boolean>
  userOverrides?: Record<string, boolean>
  overrides: Record<string, boolean>
  effective: Record<string, boolean>
  mcpServers: SharedPolicyMCPServer[]
  // moduleCapabilities are settings the enabled modules add, each under its policy key (module:<id>.<name>,
  // or the bare key a module kept from before module keys).
  moduleCapabilities?: SharedPolicyModuleCapability[]
  shared?: boolean
}

export interface SharedPolicyCapability {
  key: string
  title: string
  description?: string
}

export interface SharedPolicyModuleCapability {
  key: string
  module: string
  title: string
  description?: string
}

export interface SharedPolicyPatch {
  overrides: Record<string, boolean | null>
}
