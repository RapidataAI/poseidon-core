import { GlobalKeys } from '@/components/GlobalKeys'
import { KeyFeedback } from '@/components/KeyFeedback'
import { KeyboardShortcuts } from '@/components/KeyboardShortcuts'
import { MaintenanceBanner, MaintenancePage } from '@/components/Maintenance'
import { NewVersionBanner } from '@/components/NewVersionBanner'
import { NoAccessPage } from '@/components/NoAccessPage'
import { CodeZoom } from '@/components/CodeZoom'
import { UndoToast } from '@/components/UndoToast'
import { ShareDialogHost } from '@/components/chat/share/ShareDialog'
import { VariantSwitcher } from '@/components/VariantSwitcher'
import { useMaintenance, useUser } from '@/api/hooks'
import { coreLayouts } from '@/layouts/tide'
import { useActiveLayout } from '@/lib/layout'
import { useRememberPageBeforeSettings } from '@/lib/pageBeforeSettings'
import { ModuleHooksProvider } from '@/modules/HookIsolation'
import { shellSlot } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'

// LayoutHost is the route element over every page: the active layout, and beside
// it what no layout may drop: the keys no page owns, ⌘/Ctrl+scroll code zoom, the shortcut sheet, the Share dialog, the undo toast, the new-version banner, a mock-up's
// variant switcher and the modules' overlays. While maintenance is on, a non-admin gets its page instead.
export function LayoutHost() {
  const active = useActiveLayout()
  const Layout = active.Component
  const DefaultLayout = coreLayouts()[0].Component
  const maintenance = useMaintenance().data
  const user = useUser().data
  useRememberPageBeforeSettings()
  if (maintenance?.on && !maintenance.admin) return <MaintenancePage state={maintenance} />
  if (user?.role === 'none') return <NoAccessPage email={user.email} />
  return (
    <ModuleHooksProvider>
      <SlotBoundary moduleId={active.id} slot="layout" resetKey={active.id} fallback={<DefaultLayout />}>
        <Layout />
      </SlotBoundary>
      {maintenance?.on && <MaintenanceBanner state={maintenance} />}
      <GlobalKeys />
      <KeyboardShortcuts />
      <KeyFeedback />
      <CodeZoom />
      <ShareDialogHost />
      <UndoToast />
      <NewVersionBanner />
      <VariantSwitcher />
      {shellSlot('ShellOverlay').map(({ id, Component }) => (
        <SlotBoundary key={id} moduleId={id} slot="ShellOverlay">
          <Component />
        </SlotBoundary>
      ))}
    </ModuleHooksProvider>
  )
}
