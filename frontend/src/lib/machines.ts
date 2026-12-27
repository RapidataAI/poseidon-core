import type { MachineOption, Session } from '@/api/types'

export const STANDARD_MACHINE = 'standard'
export const HIGHMEM_MACHINE = 'highmem'

export function sessionMachine(session?: Session): string {
  return session?.machine || STANDARD_MACHINE
}

export function machineLabel(machines: MachineOption[] | undefined, name: string): string {
  return machines?.find((m) => m.name === name)?.label ?? (name === STANDARD_MACHINE ? 'Standard' : name)
}

// switchTargets are the machines a live session may restart onto: only between
// switchable profiles, since a GPU node cannot attach the session's disk.
export function switchTargets(machines: MachineOption[] | undefined, current: string): MachineOption[] {
  const cur = machines?.find((m) => m.name === current)
  if (!machines || !cur?.switchable) return []
  return machines.filter((m) => m.switchable && m.name !== current)
}

// oomSinceStart reports an OOM kill in the session's current pod; a restart
// starts a new pod and clears it.
export function oomSinceStart(session?: Session): boolean {
  if (!session?.lastOOMKill) return false
  if (!session.startTime) return true
  return Date.parse(session.lastOOMKill) >= Date.parse(session.startTime)
}
