import { ShieldCheck, ShieldOff, ShieldX, TimerOff, Undo2 } from 'lucide-react'
import { runChatRouteId } from '@/lib/chat'
import { defineModule } from '@/modules/types'
import { ChangeSetCalls } from './ChangeSetCalls'
import { DelegatesPanel } from './DelegatesPanel'
import { McpChangePage } from './McpChangePage'
import { McpServersPanel } from './McpServersPanel'
import { PendingChangeCards } from './PendingChangeCards'

const calls = { noun: 'calls', Component: ChangeSetCalls }

// MCP servers in Settings, and the change sets the gateway holds for their account's owner.
export default defineModule({
  id: 'mcp',
  title: 'MCP servers',
  routes: [{ path: 'inbox/mcp-changes/:changeId', element: <McpChangePage /> }],
  inbox: [
    {
      kind: 'mcp_change',
      key: 'mcpChanges',
      order: 30,
      label: 'Account changes to approve',
      colorVar: 'var(--status-waiting)',
      empty: 'No account changes awaiting your approval',
      itemKey: (it, i) => `mcp:${it.changeId ?? `${it.vessel}:${i}`}`,
      href: (it) =>
        it.vessel
          ? `/chat/${encodeURIComponent(runChatRouteId({ sessionKey: it.sessionKey ?? '', vesselName: it.vessel }))}`
          : it.changeId
            ? `/inbox/mcp-changes/${it.changeId}`
            : undefined,
    },
  ],
  sessionOverlays: {
    pendingMcpChanges: { needsYou: (changes) => changes.some((c) => !c.proposedBy), ChatCard: PendingChangeCards },
  },
  // The slug is where the gateway's connect callback lands (mcpgrant settledPath): keep it.
  settings: [
    {
      section: 'mcp-servers',
      id: 'mcp-servers',
      title: 'MCP servers',
      blurb:
        'The tool servers your sessions start with, from your packs: org and platform for everyone, plus your own. Sign in to the hosted ones here; key-based ones read their key from Secrets.',
      Panel: McpServersPanel,
    },
    {
      section: 'mcp-servers',
      id: 'mcp-proposers',
      title: 'Proposals from teammates',
      blurb:
        "Teammates whose sessions may propose changes to one of your sign-in servers, such as an invite from your calendar. Each proposal waits in your Inbox until you approve it, and runs as you; their sessions never read your account.",
      Panel: DelegatesPanel,
    },
  ],
  actionNotes: {
    'mcp.applied': { icon: ShieldCheck, tint: 'text-status-done', title: 'Change set applied', detail: calls },
    'mcp.failed': { icon: ShieldX, tint: 'text-status-failed', title: 'Change set failed', detail: calls },
    'mcp.rejected': { icon: ShieldOff, tint: 'text-status-failed', title: 'Change set rejected', detail: calls },
    'mcp.expired': { icon: TimerOff, tint: 'text-text-muted', title: 'Change set expired', detail: calls },
    'mcp.withdrawn': { icon: Undo2, tint: 'text-text-muted', title: 'Change set withdrawn', detail: calls },
  },
})
