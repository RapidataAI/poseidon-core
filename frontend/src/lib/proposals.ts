import type { Subtask } from '@/api/types'

// proposalNoun labels what a parked decomposition would actually create. An
// all-detached split creates no sub-features at all — it creates features beside
// this one, which report nothing back — so calling every proposal "sub-features"
// would misdescribe the one shape a human most needs to read correctly before
// approving it.
export function proposalNoun(subtasks: Subtask[], plural: boolean) {
  return proposalSizeNoun({ subtasks: subtasks.length, detached: subtasks.filter((t) => t.detached).length }, plural)
}

// proposalSizeNoun is proposalNoun from a summary's proposalSize.
export function proposalSizeNoun(size: { subtasks: number; detached: number }, plural: boolean) {
  if (size.detached === 0) return plural ? 'sub-features' : 'sub-feature'
  if (size.detached === size.subtasks) return plural ? 'new features' : 'new feature'
  return plural ? 'sub-features + new features' : 'sub-feature'
}
