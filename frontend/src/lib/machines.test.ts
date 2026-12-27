import { describe, expect, it } from 'vitest'
import type { MachineOption, Session } from '@/api/types'
import { oomSinceStart, switchTargets } from './machines'

const machines: MachineOption[] = [
  { name: 'standard', label: 'Standard', switchable: true },
  { name: 'gpu-l4', label: 'GPU (NVIDIA L4)', switchable: false },
  { name: 'highmem', label: 'High memory (104 GB)', switchable: true },
]

const session = (s: Partial<Session>) => ({ name: 's', phase: 'Running', ready: true, mode: 'cli', createdAt: '', ...s }) as Session

describe('switchTargets', () => {
  it.each([
    [machines, 'standard', ['highmem']],
    [machines, 'highmem', ['standard']],
    [machines, 'gpu-l4', []],
    [undefined, 'standard', []],
  ])('offers only the other switchable machines (%#)', (list, current, want) => {
    expect(switchTargets(list, current).map((m) => m.name)).toEqual(want)
  })
})

describe('oomSinceStart', () => {
  it('flags an OOM kill in the current pod only', () => {
    expect(oomSinceStart(session({}))).toBe(false)
    expect(oomSinceStart(session({ startTime: '2026-10-13T10:00:00Z', lastOOMKill: '2026-10-13T10:05:00Z' }))).toBe(true)
    expect(oomSinceStart(session({ startTime: '2026-10-13T11:00:00Z', lastOOMKill: '2026-10-13T10:05:00Z' }))).toBe(false)
  })
})
