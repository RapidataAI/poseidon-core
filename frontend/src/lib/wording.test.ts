import { describe, expect, it, vi } from 'vitest'
import { stateReasonLabel, word } from './wording'
import { PHASE_LABEL } from './sessions'

vi.mock('@/modules/slots', async (load) => ({
  ...(await load<typeof import('@/modules/slots')>()),
  wordingContributions: () => [
    { 'phase.running': 'Sailing', 'reason.failed': 'Eaten by the kraken' },
    { 'phase.running': 'Ignored', 'sleep.after': (idle: string) => `Docks after ${idle} idle` },
  ],
}))

describe('word', () => {
  it.each([
    ['the first contributor that sets a line', () => PHASE_LABEL.Running, 'Sailing'],
    ['a later contributor for a line the first leaves', () => word('sleep.after', '5 min'), 'Docks after 5 min idle'],
    ['core plain where none sets it', () => word('phase.sleeping'), 'Sleeping'],
    ['the failed state reason', () => stateReasonLabel('Vessel failed'), 'Eaten by the kraken'],
    ['any other reason as sent', () => stateReasonLabel('Every PR closed unmerged'), 'Every PR closed unmerged'],
  ])('words %s', (_, read, want) => {
    expect(read()).toBe(want)
  })
})
