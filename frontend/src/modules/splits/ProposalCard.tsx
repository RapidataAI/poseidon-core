import { useUser } from '@/api/hooks'
import type { Proposal, Session } from '@/api/types'
import { ProposalDecision } from '@/components/ProposalDecision'
import { proposalNoun } from '@/lib/proposals'
import { isOwnChat } from '@/lib/sessions'
import { chatEffort, chatModel, sessionHarness, type Effort, type Harness } from '@/lib/providers'

// ProposalChatCard is a parked split in its chat. A proposal is vessel-scoped: it belongs to
// the chat that owns the vessel (the conductor), never an extra session sharing the pod.
export function ProposalChatCard({ value, session, chatId }: { value: Proposal; session: Session; chatId: string }) {
  const { data: me } = useUser()
  if (!isOwnChat({ id: chatId }, session)) return null
  const owner = !session.ownerId || session.ownerId === me?.id ? undefined : (session.ownerName ?? session.ownerEmail ?? 'the owner')
  return (
    <ProposalCard
      name={session.name}
      owner={owner}
      proposal={value}
      inherited={chatModel({ id: chatId }, session) ?? ''}
      inheritedEffort={chatEffort({ id: chatId }, session)}
      harness={sessionHarness(session)}
    />
  )
}

// ProposalCard surfaces a parked decomposition proposal inline in the chat, so a
// leaf vessel that decides to split mid-conversation can be approved from here —
// not only from a module's own list of them. Both render the same ProposalDecision, so
// approving spawns the children identically either way.
//
// inherited / harness are the agent this chat itself runs, which is what each
// child gets unless the approver moves that row — so the card names what it is
// about to book compute on instead of leaving it to be discovered afterwards.
function ProposalCard({
  name,
  proposal,
  inherited,
  inheritedEffort,
  harness,
  owner,
}: {
  name: string
  // owner names who approves when it isn't the viewer; only they can.
  owner?: string
  proposal: Proposal
  inherited: string
  inheritedEffort: Effort
  harness: Harness
}) {
  return (
    <div className="mx-auto flex w-full max-w-[80%] flex-col gap-2.5 rounded-xl border border-status-waiting/30 bg-status-waiting/5 p-4">
      <div>
        <div className="flex items-center justify-between">
          <span className="type-label text-status-waiting">
            Proposed {proposalNoun(proposal.subtasks, proposal.subtasks.length !== 1)}
          </span>
          <span className="type-meta text-text-body">{proposal.subtasks.length}</span>
        </div>
        <p className="mt-0.5 type-meta text-text-faint">{owner ? `awaiting ${owner}'s approval` : 'awaiting your approval'}</p>
      </div>
      <ProposalDecision
        vessel={name}
        proposal={proposal}
        inherited={inherited}
        inheritedEffort={inheritedEffort}
        harness={harness}
        canApprove={!owner}
      />
    </div>
  )
}
