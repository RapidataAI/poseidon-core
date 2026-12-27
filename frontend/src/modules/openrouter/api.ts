import { useQuery } from '@tanstack/react-query'
import { request } from '@/api/client'
import type { OpenRouterCatalog } from './types'

export const qk = {
  openRouterModels: ['openrouter-models'] as const,
}

// The OpenRouter catalog is identical for every user and the gateway already
// caches it for an hour, so the client holds it for the session rather than
// re-fetching on every picker open.
export function useOpenRouterModels(enabled = true) {
  return useQuery({
    queryKey: qk.openRouterModels,
    queryFn: () => request<OpenRouterCatalog>('/api/models/openrouter'),
    enabled,
    retry: false,
    staleTime: 30 * 60 * 1000,
  })
}
