import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { MutationCache, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { BrowserRouter } from 'react-router-dom'
// Inter (with its optical-size axis, for the display cut) and JetBrains Mono are bundled
// rather than fetched so the gateway-embedded SPA stays self-contained behind OIDC.
import '@fontsource-variable/jetbrains-mono'
import '@fontsource-variable/inter/opsz.css'
// index.css before any app import: an app file imported above it puts its CSS (a module's
// theme) ahead of the palette. cssOrder.test.ts fails on that.
import './index.css'
import '@/modules/install'
import { qk } from '@/api/hooks'
import { TooltipProvider } from '@/components/ui/tooltip'
import App from './App.tsx'
import { applyTheme } from './lib/theme.ts'
import { applyCodeTheme } from '@/lib/codeTheme'
import { applyFonts } from './lib/fonts.ts'
import { applyCodeZoom } from './lib/codeZoom.ts'
import { startOutbox } from './lib/outbox.ts'
import { setupTelemetry } from '@/telemetry/setup.ts'
import { bootContributors, serviceWorkerScripts } from '@/modules/slots'
import { RootErrorBoundary } from '@/modules/SlotBoundary'
import { installRoutePrefetch, installStaleChunkReload } from '@/lib/lazyPage'

// Static, not lazy: tracing patches `fetch`, and the first API calls fire before a lazy chunk
// arrives, so they would carry no traceparent. No-ops without a collector endpoint.
try {
  setupTelemetry()
} catch (e) {
  console.debug('telemetry setup skipped', e)
}

// Apply the persisted/system theme before first paint to avoid a flash; modules
// that paint before React does boot here too.
applyTheme()
applyFonts()
applyCodeZoom()
applyCodeTheme()
bootContributors()
installRoutePrefetch()

installStaleChunkReload()

// Register the service worker only in production builds — it makes the
// dashboard an installable PWA and caches hashed assets. Skipped in dev so it
// can't interfere with Vite HMR or the MOCK backend.
if (import.meta.env.PROD && 'serviceWorker' in navigator) {
  window.addEventListener('load', () => {
    const imports = new URLSearchParams(serviceWorkerScripts().map((src) => ['import', src])).toString()
    navigator.serviceWorker.register(imports ? `/sw.js?${imports}` : '/sw.js').catch(() => {
      // A failed registration just means no offline caching / install prompt;
      // the dashboard works regardless, so swallow it.
    })
  })
}

// Any successful write may move a badge, so the navigation snapshot re-reads after each one.
const queryClient: QueryClient = new QueryClient({
  mutationCache: new MutationCache({
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: qk.navigation }),
  }),
  defaultOptions: {
    queries: {
      // The dashboard polls; a short stale time avoids redundant refetches
      // between the interval and window-focus triggers.
      staleTime: 1000,
      refetchOnWindowFocus: false,
    },
  },
})

// Resume the send queue before the first render: a message left undelivered by a
// gateway restart (or a closed tab) is retried without waiting for the user to
// open that chat again.
startOutbox(queryClient)

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <RootErrorBoundary>
      <QueryClientProvider client={queryClient}>
        <BrowserRouter>
          <TooltipProvider delayDuration={300}>
            <App />
          </TooltipProvider>
        </BrowserRouter>
      </QueryClientProvider>
    </RootErrorBoundary>
  </StrictMode>,
)
