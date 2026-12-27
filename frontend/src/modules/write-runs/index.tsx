import { Play, Terminal } from 'lucide-react'
import { lazyPage } from '@/lib/lazyPage'
import { runChatRouteId } from '@/lib/chat'
import { defineModule } from '@/modules/types'
import { useMyRunsGroupBadge, useRunsBadge } from './api'
import { PendingRunCards } from './PendingRunCards'

const RunsPage = lazyPage(() => import('./RunsPage').then((m) => m.RunsPage))

// Write runs (docs/design/write-access.md): the review and audit page, the approval card in the
// proposing chat, and the Inbox section of a person's own parked scripts.
export default defineModule({
  id: 'write-runs',
  title: 'Write runs',
  routes: [{ path: 'runs', element: <RunsPage /> }],
  navTabs: [
    {
      id: 'runs',
      label: 'Write runs',
      path: '/runs',
      icon: Terminal,
      match: ['/runs'],
      group: 'inbox',
      order: 20,
      badge: useRunsBadge,
      groupBadge: useMyRunsGroupBadge,
    },
  ],
  actionIcons: { run: Play },
  inbox: [
    {
      kind: 'write_run',
      key: 'writeRuns',
      order: 20,
      label: 'Write runs awaiting you',
      colorVar: 'var(--status-waiting)',
      empty: 'No write runs awaiting a decision',
      itemKey: (it, i) => `run:${it.runId ?? `${it.vessel}:${i}`}`,
      href: (it) =>
        it.vessel ? `/chat/${encodeURIComponent(runChatRouteId({ sessionKey: it.sessionKey ?? '', vesselName: it.vessel }))}` : undefined,
    },
  ],
  // A parked script needs a human like a decomposition does, and stays derived for the same
  // reason: the reviewer may take minutes, by when the pod has slept and is no longer 'waiting'.
  sessionOverlays: {
    pendingRuns: { needsYou: (runs) => runs.length > 0, ChatCard: PendingRunCards },
  },
})
