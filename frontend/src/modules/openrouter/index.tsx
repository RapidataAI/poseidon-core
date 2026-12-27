import { useCredentials, useSharedCredentials } from '@/api/hooks'
import { defineModule } from '@/modules/types'
import type { AgentAvailability } from '@/modules/types'
import { useOpenRouterModels } from './api'
import { OpenCodeGlyph } from './glyph'
import { endpointGroups, OPENCODE_DEFAULT_MODEL, OPENROUTER_PREFIX, openRouterGroups } from './models'
import { OpenRouterSlot } from './OpenRouterSlot'
import type { OpenRouterCatalog } from './types'

// OpenCode, the OpenRouter catalog and the OpenRouter key slot; the key itself is core's
// credential (Settings → Credentials, the shared key).

// A key of the caller's own or the deployment's shared one launches OpenCode and OpenRouter
// models; without one, a deployment endpoint still launches OpenCode. Per-user credentials answering
// 501 means the create call's key gate does not apply.
function useOpenRouterAvailability(): AgentAvailability {
  const creds = useCredentials()
  const shared = useSharedCredentials()
  const keyed = creds.isError || !!creds.data?.hasOpenRouter || !!shared.data?.hasOpenRouter
  const settled = creds.isSuccess || creds.isError
  const endpoints = useOpenRouterModels(settled && !keyed).data?.providers ?? []
  if (keyed) {
    return {
      harnesses: {
        opencode: { ok: true, detail: 'native · OpenRouter' },
      },
    }
  }
  const missing = {
    ok: false,
    detail: 'needs an OpenRouter key',
    fix: 'OpenRouter models bill against an OpenRouter API key. Add one under Settings → Credentials, or ask an admin to install the shared one.',
  }
  if (endpoints.length > 0) {
    return {
      harnesses: { opencode: { ok: true, detail: `native · ${endpoints.map((e) => e.name || e.id).join(', ')}` } },
      providers: { openrouter: missing },
    }
  }
  return {
    harnesses: {
      opencode: {
        ok: false,
        detail: 'needs an OpenRouter key',
        fix: 'OpenCode runs on OpenRouter. Add a key under Settings → Credentials, or ask an admin to install the shared one.',
      },
    },
    providers: { openrouter: missing },
  }
}

export default defineModule({
  id: 'openrouter',
  title: 'OpenRouter',
  routes: [],
  agents: {
    harnesses: [
      {
        id: 'opencode',
        label: 'OpenCode',
        order: 20,
        defaultModel: OPENCODE_DEFAULT_MODEL,
        tint: 'var(--agent-violet)',
        Glyph: OpenCodeGlyph,
      },
    ],
    providers: [
      {
        id: 'openrouter',
        label: 'OpenRouter',
        family: 'OpenRouter',
        order: 20,
        vesselProvider: 'claude',
        owns: (model: string) => model.startsWith(OPENROUTER_PREFIX),
        harnesses: [
          { harness: 'claude', tag: 'catalog' },
          { harness: 'opencode', tag: 'catalog' },
        ],
        catalog: true,
        useCatalog: (enabled: boolean) => useOpenRouterModels(enabled).data,
        // A deployment endpoint's models sit under OpenCode's tab too: they run in no other harness.
        groups: (h: string, catalog: unknown) => {
          const c = catalog as OpenRouterCatalog | undefined
          return [...openRouterGroups(c?.models), ...(h === 'opencode' ? endpointGroups(c?.providers) : [])]
        },
        // The openrouter/ segment is the same on every row; the vendor is the useful half.
        shortLabel: (id: string) => id.slice(OPENROUTER_PREFIX.length),
        Glyph: OpenCodeGlyph,
      },
    ],
    useAvailability: useOpenRouterAvailability,
  },
  credentials: [
    { id: 'openrouter', order: 20, Slot: OpenRouterSlot, errors: ['needs_openrouter_key'] },
  ],
})
