import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { request } from '@/api/client'
import { qk as coreKeys } from '@/api/hooks'
import type { Connection, McpChangeSet, McpDelegation } from './types'

export type { Connection, McpChangeSet, McpDelegation }

export const qk = {
  // Under core's qk.packs, so publishing a pack file (mcp/<id>.yaml included) refreshes the list.
  connections: ['packs', 'connections'] as const,
  mcpChange: (id: number) => ['mcpChange', id] as const,
  delegations: ['mcpDelegations'] as const,
}

// useConnections lists the oauth MCP servers in the caller's packs and which ones they connected.
export function useConnections() {
  return useQuery({
    queryKey: qk.connections,
    queryFn: () => request<Connection[]>('/api/connections'),
    retry: false,
    staleTime: 60 * 1000,
  })
}

export function useDisconnect() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => request<void>(`/api/connections/${encodeURIComponent(id)}`, { method: 'DELETE' }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: qk.connections })
    },
  })
}

let removals: Promise<unknown> = Promise.resolve()
const publishedRev = new Map<string, number>()

// useRemoveServer deletes mcp/<id>.yaml at the revision seen when Remove was pressed, advanced by
// removals queued before it, so a page leaving mid-window still sends the DELETE (keepalive) first.
export function useRemoveServer() {
  const qc = useQueryClient()
  return (c: Connection, seenRev: number) => {
    const run = removals.then(async () => {
      const baseRev = Math.max(seenRev, publishedRev.get(c.pack) ?? 0)
      const { rev } = await request<{ rev: number }>(`/api/packs/${c.pack}/files/mcp/${c.id}.yaml`, {
        method: 'DELETE',
        body: { content: '', baseRev, message: `remove MCP server ${c.id}` },
        keepalive: true,
      })
      publishedRev.set(c.pack, rev)
      if (!c.connected) return
      await request<void>(`/api/connections/${encodeURIComponent(c.id)}`, { method: 'DELETE', keepalive: true }).catch(() => {
        throw new Error(`Removed ${c.title}, but signing it out failed; add it again to disconnect it.`)
      })
    })
    removals = run.catch(() => {})
    return run.finally(() =>
      Promise.all(
        [coreKeys.packs, ['packFile', c.pack], coreKeys.packRevisions(c.pack)].map((queryKey) => qc.invalidateQueries({ queryKey })),
      ),
    )
  }
}

// useMcpChange reads one held change set. Its calls come back only for the account owner.
export function useMcpChange(id: number | undefined) {
  return useQuery({
    queryKey: qk.mcpChange(id ?? 0),
    queryFn: () => request<McpChangeSet>(`/api/mcp-changes/${id!}`),
    enabled: !!id,
    retry: false,
  })
}

function invalidateMcpChange(qc: ReturnType<typeof useQueryClient>, id: number) {
  void qc.invalidateQueries({ queryKey: qk.mcpChange(id) })
  void qc.invalidateQueries({ queryKey: coreKeys.sessions })
  void qc.invalidateQueries({ queryKey: ['inbox'] })
}

// useApproveMcpChange sends the held calls upstream. sha256 binds the approval to the calls the
// owner reviewed; a call that joined since makes the gateway refuse.
export function useApproveMcpChange() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { id: number; sha256: string }) =>
      request<McpChangeSet>(`/api/mcp-changes/${v.id}/approve`, { method: 'POST', body: { sha256: v.sha256 } }),
    onSettled: (_set, _err, v) => invalidateMcpChange(qc, v.id),
  })
}

// useRejectMcpChange declines the set; the reason is delivered into the chat.
export function useRejectMcpChange() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { id: number; reason?: string }) =>
      request<McpChangeSet>(`/api/mcp-changes/${v.id}/reject`, { method: 'POST', body: { reason: v.reason ?? '' } }),
    onSettled: (_set, _err, v) => invalidateMcpChange(qc, v.id),
  })
}

// useDelegations lists the teammates the caller lets propose changes, per server.
export function useDelegations() {
  return useQuery({
    queryKey: qk.delegations,
    queryFn: () => request<McpDelegation[]>('/api/mcp-delegations'),
    retry: false,
  })
}

export function useAddDelegation() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (d: { proposer: string; serverId: string }) =>
      request<McpDelegation>('/api/mcp-delegations', { method: 'POST', body: d }),
    onSettled: () => void qc.invalidateQueries({ queryKey: qk.delegations }),
  })
}

// useRemoveDelegation also rejects that teammate's pending proposals to the server.
export function useRemoveDelegation() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (d: { proposer: string; serverId: string }) =>
      request<void>(
        `/api/mcp-delegations?proposer=${encodeURIComponent(d.proposer)}&serverId=${encodeURIComponent(d.serverId)}`,
        { method: 'DELETE' },
      ),
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: qk.delegations })
      void qc.invalidateQueries({ queryKey: ['inbox'] })
    },
  })
}
