// Wire types of the write-run loop (docs/design/write-access.md). Import-free: the mock
// gateway reads them too.

// AgentRun is one proposed script, the unit of approval: the grant is bound to the hash of
// these exact bytes, so `script` is rendered verbatim and never reformatted.
export interface AgentRun {
  id: number
  vesselName: string
  sessionKey?: string
  // The proposing session's owner: the email is the identity of record, the name a label the
  // server resolves from the user directory (absent for an owner it no longer knows).
  authorId?: string
  authorEmail?: string
  authorName?: string
  slug?: string
  intent: string
  blastRadius?: string
  // Present on the single-run read only — the audit feed omits it.
  script?: string
  args?: string[]
  sha256: string
  capabilities: string[]
  // Structured access grants approved with the script, hashed into sha256.
  accessGrants?: AccessGrant[] | null
  // Provider-rendered 1:1 presentation of accessGrants for reviewers.
  accessGrantViews?: AccessGrantView[] | null
  // True when stored grants could not be decoded; approval must be disabled.
  accessGrantsError?: boolean
  dryRunOutput?: string
  // Advisory findings shown NEXT TO the script (a sourced PVC file, a curl|bash, an eval) that
  // make an approval mean less than it appears to; only the reviewer can judge them.
  warnings?: string[]
  status: AgentRunStatus
  // When an undecided run expires; absent once it is decided.
  proposalExpiresAt?: string
  approverEmail?: string
  approvedAt?: string
  grantExpiresAt?: string
  maxRuns: number
  runsUsed: number
  rejectReason?: string
  timeoutSeconds: number
  startedAt?: string
  finishedAt?: string
  exitCode?: number
  createdAt: string
  // Whether a start would succeed right now — computed server-side so the UI
  // never has to reason about TTL arithmetic.
  runnable: boolean
  lineCount: number
  logPath?: string
  // The run this one corrects, on the single-run read only.
  replaces?: ReplacedRun
}

export interface ReplacedRun {
  id: number
  status: AgentRunStatus
  // Decides whether script, arguments and grants are the same: JSON.parse rounds large numbers in them.
  sha256: string
  // Whether the reader approved those bytes; if not, the difference alone would hide what they never read.
  approvedByYou: boolean
  intent: string
  blastRadius?: string
  script: string
  args?: string[]
  capabilities: string[]
  accessGrants?: AccessGrant[] | null
  exitCode?: number
  output?: string
}

// AccessGrant is one provider-owned structured grant bound into sha256.
export interface AccessGrant {
  kind: string
  spec: unknown
  meta?: unknown
}

// AccessGrantView is the provider-rendered reviewer presentation of one AccessGrant row.
export interface AccessGrantView {
  kind: string
  action: string
  target: string
  severity?: 'read' | 'write' | 'destructive' | string
  metricLabel?: string
  metricValue?: string
  metricTitle?: string
  footnote?: string
}

export type AgentRunStatus =
  | 'proposed'
  | 'approved'
  | 'running'
  | 'succeeded'
  | 'failed'
  | 'rejected'
  | 'expired'
  | 'withdrawn'

export interface AgentRunListResponse {
  items: AgentRun[]
}

// AgentRunEvent is one entry of a run's audit trail (state transitions; the log
// chunks come back concatenated in `log`).
export interface AgentRunEvent {
  seq: number
  kind: 'proposed' | 'approved' | 'rejected' | 'started' | 'log' | 'finished' | 'expired' | 'withdrawn'
  actor?: string
  stream?: string
  body?: string
  exitCode?: number
  at: string
}

export interface AgentRunLogResponse {
  runId: number
  status: AgentRunStatus
  log: string
  events: AgentRunEvent[]
}

// RunCapability is one entry of the capability catalog, unavailable ones included, so a
// person sees how much of the write set is live in this cluster.
export interface RunCapability {
  name: string
  scopeNeeded?: boolean
  phase: number
  summary?: string
  neverDoes?: string
  available: boolean
  unavailable?: string
  // Optional API host a minted capability's token works against.
  apiHost?: string
  scopes?: string[]
}

export interface RunCapabilitiesResponse {
  capabilities: RunCapability[]
  grantDefaults: {
    maxRuns: number
    ttlMinutes: number
    maxRunsCeiling: number
    ttlCeilingMins: number
  }
}

// ApproveRunRequest is the approval body. Capabilities may only NARROW the proposed set: the
// server refuses anything wider, since the script was reviewed against what it asked for.
export interface ApproveRunRequest {
  ttlMinutes?: number
  maxRuns?: number
  capabilities?: string[]
  startNow?: boolean
  // Binds approval to the exact hash the reviewer inspected; required for v2 accessGrants runs.
  sha256?: string
}

declare module '../../api/types' {
  interface Session {
    // Scripts this session proposed that await a human's approval, derived on every read.
    pendingRuns?: AgentRun[]
  }
  interface InboxItem {
    // runId identifies a write_run; its approval card lives in the chat that proposed it.
    runId?: number
  }
}
