import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { request } from '@/api/client'
import { patchSessions, qk as core, restoreSessions } from '@/api/hooks'
import { optimistic, patch } from '@/lib/optimistic'
import { useNavigationBadge, type NavBadge } from '@/lib/navBadges'
import type {
  AgentRun,
  AgentRunListResponse,
  AgentRunLogResponse,
  ApproveRunRequest,
  RunCapabilitiesResponse,
} from './types'

export const qk = {
  runs: (vessel?: string) => ['runs', vessel ?? ''] as const,
  run: (id: number) => ['run', id] as const,
  runLog: (id: number) => ['runLog', id] as const,
  runCapabilities: ['runCapabilities'] as const,
}

// The session list's cadences: fast while a run executes, the idle one otherwise.
const BUSY_MS = 2000
const IDLE_MS = 5000

// useRuns lists the team-wide audit feed, or one session's runs given a vessel, polling on the
// idle cadence so a run that starts or finishes elsewhere surfaces without a reload.
export function useRuns(vessel?: string) {
  return useQuery({
    queryKey: qk.runs(vessel),
    queryFn: () =>
      request<AgentRunListResponse>(
        vessel ? `/api/runs?vessel=${encodeURIComponent(vessel)}` : '/api/runs',
      ),
    refetchInterval: IDLE_MS,
    select: (data): AgentRun[] => data.items ?? [],
    retry: false,
  })
}

// useRun reads one run with its full script — the review view. Polls while the
// run is live (a running script streams output) and stops once it is terminal.
export function useRun(id: number | undefined) {
  return useQuery({
    queryKey: qk.run(id ?? 0),
    queryFn: () => request<AgentRun>(`/api/runs/${id!}`),
    enabled: !!id,
    retry: false,
    refetchInterval: (query) => {
      const run = query.state.data
      if (!run) return IDLE_MS
      return run.status === 'running' ? BUSY_MS : false
    },
  })
}

// useRunLog reads a run's output and state-transition trail from the gateway's audit record,
// so it resolves long after the session and its volume are gone.
export function useRunLog(id: number | undefined, live = false) {
  return useQuery({
    queryKey: qk.runLog(id ?? 0),
    queryFn: () => request<AgentRunLogResponse>(`/api/runs/${id!}/log`),
    enabled: !!id,
    retry: false,
    refetchInterval: live ? BUSY_MS : false,
  })
}

// useRunCapabilities reads what this deployment can actually grant. Rarely
// changes (it follows a deploy), so it is cached hard.
export function useRunCapabilities() {
  return useQuery({
    queryKey: qk.runCapabilities,
    queryFn: () => request<RunCapabilitiesResponse>('/api/runs/capabilities'),
    staleTime: 5 * 60_000,
    retry: false,
  })
}

// invalidateRun refreshes everything a decision can move: the run, its log, the feed, and the
// session list (a card's "needs you" flag follows the proposal). Awaited, so a card drawn as
// decided never flashes back to its buttons between the response and the refetch.
function invalidateRun(qc: ReturnType<typeof useQueryClient>, id: number) {
  return Promise.all([
    qc.invalidateQueries({ queryKey: qk.run(id) }),
    qc.invalidateQueries({ queryKey: qk.runLog(id) }),
    qc.invalidateQueries({ queryKey: ['runs'] }),
    qc.invalidateQueries({ queryKey: core.sessions }),
  ])
}

// decideNow draws run id as status in every cached view and drops it from its chat's pending cards.
async function decideNow(qc: ReturnType<typeof useQueryClient>, id: number, status: AgentRun['status']) {
  const set = (r: AgentRun) => (r.id === id ? { ...r, status } : r)
  const undo = await optimistic(qc, [
    patch<AgentRun>(qk.run(id), set),
    patch<AgentRunListResponse>(['runs'], (l) => ({ ...l, items: (l.items ?? []).map(set) })),
  ])
  const sessions = patchSessions(qc, (s) => (s.pendingRuns?.some((r) => r.id === id) ? { ...s, pendingRuns: s.pendingRuns.filter((r) => r.id !== id) } : s))
  return () => {
    undo()
    restoreSessions(qc, sessions)
  }
}

// useApproveRun creates the grant. The approver of record is the authenticated
// caller server-side — never anything this client sends.
export function useApproveRun() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { id: number; body?: ApproveRunRequest }) =>
      request<AgentRun>(`/api/runs/${v.id}/approve`, { method: 'POST', body: v.body ?? {} }),
    onMutate: (v) => decideNow(qc, v.id, v.body?.startNow ? 'running' : 'approved'),
    onError: (_e, _v, undo) => undo?.(),
    onSettled: (_run, _e, v) => invalidateRun(qc, v.id),
  })
}

// useRejectRun declines a proposal. The reason is delivered into the session as a
// prompt, so it is the reviewer's only channel back to the agent.
export function useRejectRun() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { id: number; reason?: string }) =>
      request<AgentRun>(`/api/runs/${v.id}/reject`, {
        method: 'POST',
        body: { reason: v.reason ?? '' },
      }),
    onMutate: (v) => decideNow(qc, v.id, 'rejected'),
    onError: (_e, _v, undo) => undo?.(),
    onSettled: (_run, _e, v) => invalidateRun(qc, v.id),
  })
}

// useStartRun triggers an already-approved grant (a re-run, or one approved
// without "Approve & run"). It spends one unit of the budget.
export function useStartRun() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { id: number }) =>
      request<AgentRun>(`/api/runs/${v.id}/start`, { method: 'POST' }),
    onSuccess: (_run, v) => invalidateRun(qc, v.id),
  })
}

// useRunsBadge is the Write runs tab's count: the team's queue, lit while one of the caller's own
// proposals waits.
export function useRunsBadge(): NavBadge {
  return useNavigationBadge('runs')
}

// useMyRunsGroupBadge keeps the Inbox group lit while one of the caller's proposals waits, also
// after the Inbox was opened; the Inbox's own count already lists them.
export function useMyRunsGroupBadge(): NavBadge {
  return { highlight: useRunsBadge().highlight }
}
