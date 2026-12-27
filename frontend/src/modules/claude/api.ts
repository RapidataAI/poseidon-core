import { useMutation, useQueryClient } from '@tanstack/react-query'
import { request } from '@/api/client'
import { invalidateLive, qk, useCredentials } from '@/api/hooks'
import type { Credentials, Session } from '@/api/types'
import { optimistic, patch } from '@/lib/optimistic'
import type { ClaudeToken, ClaudeTokenRequest } from './types'

const tokensUrl = '/api/user/credentials/claude/tokens'

function useCredentialsMutation<TData, TVars>(mutationFn: (vars: TVars) => Promise<TData>) {
  const qc = useQueryClient()
  return useMutation({ mutationFn, onSuccess: () => void qc.invalidateQueries({ queryKey: qk.credentials }) })
}

export function useAddClaudeToken() {
  return useCredentialsMutation((v: ClaudeTokenRequest) => request<ClaudeToken>(tokensUrl, { method: 'POST', body: v }))
}

// useUpdateClaudeToken relabels a token, at once in the cache.
export function useUpdateClaudeToken() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, ...body }: { id: string } & ClaudeTokenRequest) =>
      request<void>(`${tokensUrl}/${encodeURIComponent(id)}`, { method: 'PATCH', body }),
    onMutate: ({ id, label }) =>
      optimistic(qc, [
        patch<Credentials>(qk.credentials, (c) => ({
          ...c,
          claudeTokens: c.claudeTokens?.map((t) => (t.id === id && label !== undefined ? { ...t, label } : t)),
        })),
      ]),
    onError: (_e, _v, undo) => undo?.(),
    onSettled: () => void qc.invalidateQueries({ queryKey: qk.credentials }),
  })
}

// useMakeDefaultClaudeToken stars a token as the one new sessions mount, at once in the cache.
export function useMakeDefaultClaudeToken() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => request<void>(`${tokensUrl}/${encodeURIComponent(id)}`, { method: 'PATCH', body: { default: true } }),
    onMutate: (id) =>
      optimistic(qc, [
        patch<Credentials>(qk.credentials, (c) => ({ ...c, claudeTokens: c.claudeTokens?.map((t) => ({ ...t, default: t.id === id })) })),
      ]),
    onError: (_e, _id, undo) => undo?.(),
    onSettled: () => void qc.invalidateQueries({ queryKey: qk.credentials }),
  })
}

export function useRemoveClaudeToken() {
  return useCredentialsMutation((id: string) => request<void>(`${tokensUrl}/${encodeURIComponent(id)}`, { method: 'DELETE' }))
}

// useRemoveClaudeCredential drops every Claude token of the caller's.
export function useRemoveClaudeCredential() {
  return useCredentialsMutation<void, void>(() => request<void>(tokensUrl, { method: 'DELETE' }))
}

// useSetSessionCredentials moves a session onto one of the caller's Claude tokens; a running pod restarts.
export function useSetSessionCredentials() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { name: string; tokenId: string }) =>
      request<Session>(`/api/sessions/${encodeURIComponent(v.name)}/credentials`, { method: 'POST', body: { module: 'claude', tokenId: v.tokenId } }),
    onSuccess: (data, v) => {
      qc.setQueryData(qk.session(v.name), data)
      invalidateLive(qc)
    },
  })
}

// The credential slot's needs-attention dot: the caller has no Claude token yet.
export function useClaudeAttention(): boolean {
  const { data: creds } = useCredentials()
  return !!creds && !creds.hasClaude
}
