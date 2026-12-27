import { describe, expect, it, vi } from 'vitest'

// A module page may embed core UI (a chat transcript, the settings page). Evaluation then
// runs registry -> module -> core file -> registry while the registry is still
// initialising, so no core file may read the registry while it loads.
const registry = vi.hoisted(() => ({ ready: false }))

vi.mock('@/modules/registry', () => {
  const guard = <T>(value: T): T => {
    if (!registry.ready) throw new ReferenceError("Cannot access 'MODULES' before initialization")
    return value
  }
  return {
    get MODULES() {
      return guard([])
    },
    enabledModules: () => guard([]),
    disabledModules: () => guard([]),
  }
})

describe('core files a module may import', () => {
  it('do not read the module registry while they load', async () => {
    for (const load of [
      () => import('@/lib/navTabs'),
      () => import('@/lib/navBadges'),
      () => import('@/components/chat/ActionNote'),
      () => import('@/components/chat/ChatConversation'),
      () => import('@/components/chat/DockedChat'),
      () => import('@/layouts/tide'),
      () => import('@/components/LayoutHost'),
      () => import('@/components/LayoutPicker'),
      () => import('@/lib/layout'),
      () => import('@/lib/theme'),
      () => import('@/components/MobileTabBar'),
      () => import('@/pages/SettingsPage'),
      () => import('@/pages/settingsSections'),
      () => import('@/pages/InboxPage'),
      () => import('@/lib/inbox'),
      () => import('@/modules/slots'),
      () => import('@/modules/routes'),
      () => import('@/lib/agentCatalog'),
      () => import('@/lib/providers'),
      () => import('@/lib/favorites'),
      () => import('@/lib/sessions'),
      () => import('@/components/chat/ModelPicker'),
      () => import('@/components/CredentialsPanel'),
    ]) {
      await expect(load()).resolves.toBeDefined()
    }
    registry.ready = true
    const { allNavTabs } = await import('@/lib/navTabs')
    expect(allNavTabs().map((t) => t.id)).toContain('chat')
  })
})
