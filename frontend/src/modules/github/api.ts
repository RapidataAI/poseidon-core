import { useMutation, useQueryClient } from '@tanstack/react-query'
import { request } from '@/api/client'
import { qk } from '@/api/hooks'
import './types'

export const GITHUB_AUTHORIZE_URL = '/api/user/credentials/github/authorize'

export function useDisconnectGitHub() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => request<void>('/api/user/credentials/github', { method: 'DELETE' }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: qk.credentials })
    },
  })
}
