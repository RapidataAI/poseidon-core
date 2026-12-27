import { useState } from 'react'
import { ls } from '@/lib/storage'

export type RailSide = 'left' | 'right'

export type RailSize = { key: string; initial: number; min: number }

// useRailWidth is a side rail's width in px, kept per device under its own storage key.
export function useRailWidth({ key, initial, min }: RailSize) {
  return useState(() => {
    const v = parseFloat(ls.get(key) ?? '')
    return Number.isFinite(v) ? Math.max(min, v) : initial
  })
}
