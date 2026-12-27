import { defineModule } from '@/modules/types'
import { ProposalChatCard } from './ProposalCard'

// Splits (docs/design/feature-orchestration.md): a parked decomposition's approval card in the
// proposing chat, and the Inbox section of a person's own splits awaiting approval.
export default defineModule({
  id: 'splits',
  title: 'Splits',
  routes: [],
  inbox: [
    {
      kind: 'approval',
      key: 'approvals',
      order: 10,
      label: 'Decomposition approvals',
      colorVar: 'var(--status-waiting)',
      empty: 'No decompositions awaiting your approval',
    },
  ],
  // A parked split needs a human, and stays derived: the pod may sleep before anyone decides.
  sessionOverlays: { proposal: { needsYou: () => true, ChatCard: ProposalChatCard } },
})
