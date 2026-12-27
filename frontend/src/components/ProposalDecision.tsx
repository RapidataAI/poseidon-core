import { useState } from 'react'
import type { Proposal, Subtask } from '@/api/types'
import { useDecomposition } from '@/api/hooks'
import type { Effort, Harness } from '@/lib/providers'
import { effectiveModel, vesselProviderForModel } from '@/lib/providers'
import { ModelPicker } from '@/components/chat/ModelPicker'
import { Button } from '@/components/ui/button'

// The agent one subtask spawns on. The model id carries its own backend, so the
// pair is everything a child needs — see vesselProviderForModel for the third
// field the API wants. Effort rides along because it is per-turn spend on the
// same choice: what this one job is worth.
interface Agent {
  harness: Harness
  model: string
  effort: Effort
}

// SubtaskRow renders one proposed subtask and the agent it will spawn on, shared
// by the two surfaces that show a parked proposal (the chat's inline card and a
// module's own list) so neither can grow an affordance the other lacks.
//
// A detached entry is called out because approving it books compute for work this
// feature will never hear about again: no roll-up, no completion, a chat of its
// own. That is the point of the flag, and it's the one thing about a subtask
// a human can't infer from its goal text.
//
// The picker sits on the row rather than on the card because the children of one
// split are different jobs: the migration wants the strongest agent available and
// the changelog edit does not, and paying Opus prices for both was the only way to
// approve them together. Passing no `agent` renders the row read-only, which is
// what a decided proposal (or a surface with nothing to approve) shows.
export function SubtaskRow({
  subtask,
  agent,
  onSelect,
  disabled,
}: {
  subtask: Subtask
  agent?: Agent
  onSelect?: (agent: Agent) => void
  disabled?: boolean
}) {
  return (
    <div className="flex items-center gap-2 rounded-lg border border-border-hairline bg-surface-card px-3 py-2 type-ui text-text-body">
      <span className="min-w-0 flex-1">
        {subtask.detached && (
          <span
            title="Spawns as its own feature — it will not report back to this session"
            className="mr-1.5 rounded border border-status-waiting/40 px-1 py-px align-[1px] type-label text-status-waiting"
          >
            new feature
          </span>
        )}
        {subtask.machine && subtask.machine !== 'standard' && (
          <span
            title={`Runs on the ${subtask.machine} machine`}
            className="mr-1.5 rounded border border-border-hairline px-1 py-px align-[1px] type-label text-text-faint"
          >
            {subtask.machine}
          </span>
        )}
        {subtask.goal}
        {subtask.repo && <span className="ml-1 type-code text-text-faint">({subtask.repo})</span>}
      </span>
      {agent && onSelect && (
        <ModelPicker
          harness={agent.harness}
          model={agent.model}
          onSelect={(harness, model) => onSelect({ ...agent, harness, model })}
          effort={agent.effort}
          onEffort={(effort) => onSelect({ ...agent, effort })}
          canSwitch
          align="end"
          disabled={disabled}
          className="flex-none"
        />
      )}
    </div>
  )
}

// ProposalDecision is the approve/reject control for a parked decomposition,
// plus the agent each spawned child will run on. Shared by the two surfaces that
// decide one — the chat's inline ProposalCard and a module's own list —
// because approving in either place books the same compute, and a picker that
// existed on only one of them would make the agent depend on where you clicked.
//
// It renders the subtask list itself: the rows and the Approve button are one
// control now that each row carries a choice, and splitting them across the two
// call sites is how they would drift.
//
// `inherited` / `harness` are what the deciding node itself runs, which is what
// an untouched row spawns on. An untouched row sends no harness and no provider
// at all, so the gateway resolves inheritance at spawn time (see
// vessel.ResolveChildAgent) and a model change on the parent between now and
// approval still carries into the children. Only a row the human actually
// touched sends the full triple — the model id alone can't say which of the
// harnesses that reach its provider should run it.
const GRANT_STEP = 5
// vessel.MaxAutoGrant
const MAX_GRANT = 50

export function ProposalDecision({
  vessel,
  proposal,
  inherited,
  inheritedEffort,
  harness,
  canApprove = true,
}: {
  vessel: string
  proposal: Proposal
  inherited: string
  inheritedEffort: Effort
  harness: Harness
  canApprove?: boolean
}) {
  const decomposition = useDecomposition()
  // More children the feature may then auto-approve; the gateway caps its lifetime budget.
  const [grant, setGrant] = useState(0)
  // Keyed by index, and only for rows the human moved. Absent means "inherit",
  // which is a different instruction from "run the model this node runs" — it
  // survives a later model change on the parent.
  const [picks, setPicks] = useState<Record<number, Agent>>({})
  // What a row shows when nobody has touched it: the agent's own model pin where
  // it proposed one, otherwise the node's. Either way it names the agent that
  // will actually run, rather than a blank that has to be discovered afterwards.
  const shown = (t: Subtask, i: number): Agent =>
    picks[i] ?? {
      harness,
      model: t.model || effectiveModel(inherited, harness).id,
      effort: t.effort ?? inheritedEffort,
    }
  const approve = () =>
    decomposition.mutate({
      name: vessel,
      action: 'approve',
      autoGrant: grant,
      subtasks: proposal.subtasks.map((t, i) => {
        const pick = picks[i]
        if (!pick) return t
        return {
          ...t,
          model: pick.model,
          harness: pick.harness,
          provider: vesselProviderForModel(pick.model),
          effort: pick.effort,
        }
      }),
    })
  return (
    <>
      <div className="space-y-1.5">
        {proposal.subtasks.map((t, i) => (
          <SubtaskRow
            key={i}
            subtask={t}
            agent={shown(t, i)}
            disabled={decomposition.isPending || !canApprove}
            onSelect={(agent) => setPicks((prev) => ({ ...prev, [i]: agent }))}
          />
        ))}
      </div>
      {canApprove && (
        <div className="flex flex-wrap items-center gap-2 type-ui text-text-body">
          <span className="flex-1">Then auto-approve up to</span>
          <Button size="sm" variant="outline" aria-label="Fewer" disabled={grant === 0} onClick={() => setGrant((g) => Math.max(0, g - GRANT_STEP))}>
            −
          </Button>
          <span className="w-6 text-center type-meta text-text-body">{grant}</span>
          <Button size="sm" variant="outline" aria-label="More" disabled={grant >= MAX_GRANT} onClick={() => setGrant((g) => Math.min(MAX_GRANT, g + GRANT_STEP))}>
            +
          </Button>
          <span>more children</span>
        </div>
      )}
      <div className="flex gap-2.5">
        {canApprove && (
          <Button size="sm" className="flex-1" disabled={decomposition.isPending} onClick={approve}>
            {grant > 0 ? `Approve + ${grant} auto` : 'Approve'}
          </Button>
        )}
        <Button
          size="sm"
          variant="outline"
          className="flex-1"
          disabled={decomposition.isPending}
          onClick={() => decomposition.mutate({ name: vessel, action: 'reject' })}
        >
          Reject
        </Button>
      </div>
      {proposal.autoBudget && (
        <p className="type-meta text-text-faint">
          This feature auto-approved {proposal.autoBudget.used} of {proposal.autoBudget.limit} children.
        </p>
      )}
    </>
  )
}
