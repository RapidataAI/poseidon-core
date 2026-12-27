import type { AgentRun, ReplacedRun } from './types'

// Derivations over write runs (docs/design/write-access.md) that more than one
// surface needs — the Runs tab, the tab badge, the approval card.

// isRunOwner reports whether a run belongs to the person with userId.
export function isRunOwner(run: Pick<AgentRun, 'authorId'>, userId: string | undefined): boolean {
  return !!run.authorId && run.authorId === userId
}

export interface RunChange {
  text: string
  // What it was, where the new value alone would not say.
  was?: string
  // The run may be able to do something the last one could not.
  wider?: boolean
}

const grantLines = (r: Pick<AgentRun, 'accessGrants'>) => (r.accessGrants ?? []).map((g) => `${g.kind} ${JSON.stringify(g.spec)}`)
const without = (a: string[], b: string[]) => a.filter((x) => !b.includes(x))

// changesOf lists what differs from the run this one corrects in what it does and says it does. A dry run or a
// silence limit may differ and is not listed, so a screen may claim no more than these.
export function changesOf(run: AgentRun, was: ReplacedRun): RunChange[] {
  const out: RunChange[] = []
  const list = (text: string, items: string[], wider = false) => items.length > 0 && out.push({ text: `${text} ${items.join(', ')}`, wider })
  list('Asks for more:', without(run.capabilities, was.capabilities), true)
  list('No longer asks for', without(was.capabilities, run.capabilities))
  const [now, before] = [grantLines(run), grantLines(was)]
  if (JSON.stringify(now) !== JSON.stringify(before)) out.push({ text: `Access changed to: ${now.join(', ') || 'none'}`, was: before.join(', ') || 'none', wider: true })
  if (run.intent !== was.intent) out.push({ text: 'Description changed', was: was.intent })
  if ((run.blastRadius ?? '') !== (was.blastRadius ?? '')) out.push({ text: 'Blast radius changed', was: was.blastRadius })
  if (JSON.stringify(run.args ?? []) !== JSON.stringify(was.args ?? [])) out.push({ text: 'Arguments changed', was: (was.args ?? []).map((a) => JSON.stringify(a)).join(' ') || 'none' })
  if (run.script !== was.script) out.push({ text: 'Script changed' })
  // The page parsed both grants to the same numbers although the approved bytes differ.
  if (out.length === 0 && run.sha256 !== was.sha256) out.push({ text: 'Access changed in a value this page cannot show exactly', wider: true })
  return out
}
