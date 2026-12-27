import { RunApprovalCard } from './RunApprovalCard'
import type { AgentRun } from './types'

// Scripts this session parked for approval (docs/design/write-access.md). Scoped to the chat
// when the vessel hosts several, so a sibling chat's proposal never asks to be approved here.
export function PendingRunCards({ value, sessionKey }: { value: AgentRun[]; sessionKey: string }) {
  return value
    .filter((r) => !sessionKey || !r.sessionKey || r.sessionKey === sessionKey)
    .map((run) => <RunApprovalCard key={run.id} run={run} />)
}
