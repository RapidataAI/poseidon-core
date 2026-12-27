import { Suspense } from 'react'
import { Routes, Route, Navigate, Outlet, useLocation } from 'react-router-dom'
import { LayoutHost } from '@/components/LayoutHost'
import { ChatPage, NewChatPage } from '@/pages/ChatPage'
import { lazyPage, registerRoutePrefetch } from '@/lib/lazyPage'
import { moduleRoutes } from '@/modules/routes'
import { RouteErrorBoundary } from '@/modules/SlotBoundary'
import { useRouteChangeSpans } from '@/telemetry/routeSpans'
import { useViewerSpanAttributes } from '@/telemetry/viewer'

const InboxPage = lazyPage(() => import('@/pages/InboxPage').then((m) => m.InboxPage))
const SettingsPage = lazyPage(() => import('@/pages/SettingsPage').then((m) => m.SettingsPage))

const featureRoutes = moduleRoutes()
for (const [path, element] of [
  ['inbox', <InboxPage />],
  ['settings/*', <SettingsPage />],
] as const) {
  registerRoutePrefetch(path, element)
}

// PageLoading is the stage while a page's code arrives on a cold open; a navigation keeps the
// previous page on screen instead, since the router updates in a transition.
function PageLoading() {
  return <div className="flex h-full items-center justify-center type-body text-text-faint">Loading…</div>
}

// Route table. The chosen layout (LayoutHost) wraps every page; the stage swaps
// between chat, inbox, settings and the modules' pages. /chat/:chatId deep-links a
// conversation. Chat is in the first bundle; every other page loads with its route.
export default function App() {
  useRouteChangeSpans()
  useViewerSpanAttributes()
  const { pathname } = useLocation()
  return (
    <Routes>
      <Route element={<LayoutHost />}>
        <Route
          element={
            <RouteErrorBoundary resetKey={pathname}>
              <Suspense fallback={<PageLoading />}>
                <Outlet />
              </Suspense>
            </RouteErrorBoundary>
          }
        >
          <Route index element={<ChatPage />} />
          <Route path="new" element={<NewChatPage />} />
          <Route path="chat/:chatId" element={<ChatPage />} />
          {featureRoutes}
          <Route path="inbox" element={<InboxPage />} />
          <Route path="settings" element={<SettingsPage />} />
          <Route path="settings/:section" element={<SettingsPage />} />
          <Route path="settings/modules/:module" element={<SettingsPage />} />
          <Route path="*" element={<Navigate to="/" replace />} />
        </Route>
      </Route>
    </Routes>
  )
}
