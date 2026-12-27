import { Gauge } from 'lucide-react'
import { defineModule } from '@/modules/types'
import { ANTHROPIC, CLAUDE_CODE, useClaudeAvailability } from './agents'
import { useClaudeAttention } from './api'
import { ClaudeSlot } from './ClaudeSlot'
import { ClaudeLoginSwitch } from './CredentialPicker'

// Claude Code on Anthropic: the harness, its models, the caller's Claude tokens and the switch of a session's token.
export default defineModule({
  id: 'claude',
  title: 'Claude',
  routes: [],
  agents: { harnesses: [CLAUDE_CODE], providers: [ANTHROPIC], useAvailability: useClaudeAvailability },
  credentials: [{ id: 'claude', order: 0, Slot: ClaudeSlot, errors: ['missing_credentials'], useAttention: useClaudeAttention }],
  loginSwitch: ClaudeLoginSwitch,
  actionNotes: {
    'claude.limit': { icon: Gauge, tint: 'text-status-failed', title: 'Claude usage limit reached' },
  },
})
