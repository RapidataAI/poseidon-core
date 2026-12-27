// openrouter.Model (gateway/modules/openrouter): one row of the OpenCode model
// picker. `id` is OpenRouter's own id ("anthropic/claude-opus-5"); the id a
// session stores prefixes it with the provider ("openrouter/…"), which is what
// openRouterModelId builds. Prices are USD per million tokens.
export interface OpenRouterModel {
  id: string
  name: string
  contextLength: number
  promptPrice: number
  completionPrice: number
  free: boolean
}

// GET /api/models/openrouter. `stale` means the gateway could not refresh from
// OpenRouter and is serving its last good copy — worth surfacing, because a
// model the user cannot find may simply not be in the copy they are seeing.
export interface OpenRouterCatalog {
  models: OpenRouterModel[]
  fetchedAt: string
  stale: boolean
  // The deployment's OpenAI-compatible endpoints (modules.openrouter.providers); absent when it has none.
  providers?: OpenCodeEndpoint[]
}

// openrouter.Endpoint: a model runs in OpenCode as `${id}/${model.id}`.
export interface OpenCodeEndpoint {
  id: string
  name?: string
  models: { id: string; name?: string; contextLength?: number }[]
}

declare module '../../api/types' {
  interface Credentials {
    // The person's own OpenRouter key; read with SharedCredentials for the deployment's fallback.
    hasOpenRouter?: boolean
  }
  interface SharedCredentials {
    hasOpenRouter?: boolean
    openRouterHint?: string
  }
}
