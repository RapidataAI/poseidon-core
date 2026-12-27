// Wire types for the Claude token list (gateway/modules/claude).

export interface ClaudeUsageWindow {
  usedPercentage: number
  resetsAt?: string
}

export interface ClaudeUsage {
  fiveHour?: ClaudeUsageWindow
  sevenDay?: ClaudeUsageWindow
  observedAt: string
}

export interface ClaudeToken {
  id: string
  label?: string
  // The token new sessions mount; exactly one has it.
  default?: boolean
  mode: 'oauth' | 'api-key'
}

export interface ClaudeTokenRequest {
  token?: string
  label?: string
  // Only true: a PATCH makes this token the default.
  default?: true
}

declare module '../../api/types' {
  interface Credentials {
    hasClaude?: boolean
    claudeMode?: string // oauth | api-key | mixed
    claudeTokens?: ClaudeToken[]
    claudeUsage?: Record<string, ClaudeUsage>
    // "draw": the deployment picks a fresh session's token, the starred one is its fallback.
    claudeSelection?: 'default' | 'draw'
  }
}
