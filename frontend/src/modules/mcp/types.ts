// The module's wire types, free of imports so the mock gateway (mock/) can use them.

// One row of GET /api/connections: an MCP server in the caller's packs. For an oauth server,
// `available` is false, with `error` saying why, when the gateway cannot run its connect flow.
export interface Connection {
  id: string
  title: string
  pack: string
  auth: 'oauth' | 'key' | 'none'
  requires?: { name: string; set: boolean }[]
  available: boolean
  connected: boolean
  connectedAt?: string
  // lapse says why a grant the person made no longer serves (pkg/oauthgrant Lapse); they reconnect.
  lapse?: ConnectionLapse
  error?: string
}

export interface ConnectionLapse {
  reason: 'moved' | 'expired' | 'refused' | 'revoked'
  at?: string
  detail?: string
}

// McpChangeSet mirrors gateway/modules/mcp/dashboard.go: write calls to an oauth MCP server the
// proxy held for the account owner. calls and sha256 come only to the owner.
export type McpChangeState = 'pending' | 'approved' | 'rejected' | 'expired' | 'executed' | 'failed' | 'withdrawn'

export interface McpChangeCall {
  seq: number
  tool: string
  toolTitle?: string
  // The bytes the agent sent, verbatim; the approval is bound to them.
  arguments: string
  result?: string
  executed: boolean
  isError?: boolean
}

export interface McpChangeSet {
  id: number
  vesselName: string
  sessionKey?: string
  ownerId: string
  ownerEmail: string
  // proposedBy is the teammate whose session proposed the set to ownerEmail; absent for the owner's own.
  proposedBy?: string
  serverId: string
  serverTitle: string
  state: McpChangeState
  summary?: string
  sha256?: string
  callCount: number
  decidedBy?: string
  rejectReason?: string
  createdAt: string
  expiresAt: string
  calls?: McpChangeCall[]
  // publishes is what approving makes public, derived by the gateway; owner-only, like calls.
  publishes?: McpPublishes
}

// McpPublishes: staged images approving publishes on host for at most minutes.
export interface McpPublishes {
  host: string
  minutes: number
  // images are the owner-only dump URLs of the staged images, for thumbnails.
  images?: string[]
  // files are staged files the gateway uploads itself on approval; none becomes public.
  files?: string[]
  // error is why approving would fail the set before anything is sent.
  error?: string
}

// One row of GET /api/mcp-delegations: a teammate whose sessions may propose writes to the caller's server.
export interface McpDelegation {
  proposer: string
  serverId: string
  createdAt?: string
}

declare module '../../api/types' {
  interface Session {
    // pendingMcpChanges are write calls to an MCP server held for the account owner's approval.
    pendingMcpChanges?: McpChangeSet[]
  }
  interface InboxItem {
    // changeId identifies an mcp_change; its card lives in the chat that made the calls, or for a
    // teammate's proposal (no vessel) on its own page.
    changeId?: number
  }
}
