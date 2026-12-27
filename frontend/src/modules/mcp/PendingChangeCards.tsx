import { McpChangeCard } from './McpChangeCard'
import type { McpChangeSet } from './types'

// MCP writes held for the account owner, scoped to the chat that made the calls.
export function PendingChangeCards({ value, sessionKey }: { value: McpChangeSet[]; sessionKey: string }) {
  return value
    .filter((c) => !sessionKey || !c.sessionKey || c.sessionKey === sessionKey)
    .map((change) => <McpChangeCard key={change.id} change={change} />)
}
