import type { SharedPolicyCapability, SharedPolicyPatch, SharedPolicyResponse } from '@/api/types'

export interface CapabilityMeta {
  key: string
  label: string
  description?: string
  group: 'core' | 'mcp' | 'module'
}

const MCP_DESCRIPTION = 'Writes always wait for your approval in shared sessions.'

export function listCapabilities(data: SharedPolicyResponse): CapabilityMeta[] {
  return [
    ...(data.capabilities ?? uncataloguedCapabilities(data)).map((c) => ({
      key: c.key,
      label: c.title,
      description: c.description,
      group: 'core' as const,
    })),
    ...(data.mcpServers ?? []).map((s) => ({
      key: `mcp:${s.id}`,
      label: s.title || s.id,
      description: MCP_DESCRIPTION,
      group: 'mcp' as const,
    })),
    ...(data.moduleCapabilities ?? []).map((c) => ({
      key: c.key,
      label: c.title,
      description: c.description,
      group: 'module' as const,
    })),
  ]
}

// uncataloguedCapabilities names a catalog-less response's bare settings by their keys (a gateway older than the
// dashboard, mid-rollout), so none of them drops out.
function uncataloguedCapabilities(data: SharedPolicyResponse): SharedPolicyCapability[] {
  const moduleKeys = new Set((data.moduleCapabilities ?? []).map((c) => c.key))
  return Object.keys(data.ceiling)
    .filter((key) => !key.startsWith('mcp:') && !key.startsWith('module:') && !moduleKeys.has(key))
    .map((key) => ({ key, title: key }))
}

export function isAllowed(data: SharedPolicyResponse, key: string) {
  return Boolean(data.ceiling[key])
}

// applySharedPolicyPatch is the policy a PATCH will return: a null override falls back to the
// session's owner default (session only), then the org default, all under the ceiling.
export function applySharedPolicyPatch(data: SharedPolicyResponse, p: SharedPolicyPatch, session: boolean): SharedPolicyResponse {
  const overrides = { ...data.overrides }
  const effective = { ...data.effective }
  for (const [key, value] of Object.entries(p.overrides)) {
    if (value === null) delete overrides[key]
    else overrides[key] = value
    const fallback = (session ? data.userOverrides?.[key] : undefined) ?? data.defaults[key]
    effective[key] = Boolean(data.ceiling[key]) && Boolean(overrides[key] ?? fallback)
  }
  return { ...data, overrides, effective }
}
