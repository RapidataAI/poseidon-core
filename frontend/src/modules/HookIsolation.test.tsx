import { describe, expect, it, vi } from 'vitest'
import { act, render } from '@testing-library/react'
import { useState } from 'react'
import type { Chat } from '@/api/types'
import type { PoseidonModule, StageTab } from './types'

const tabs: StageTab[] = []
vi.mock('./registry', () => ({ enabledModules: (): Partial<PoseidonModule>[] => [{ id: 'tabs', stageTabs: tabs }] }))

const { ChatSlotHooksBridge } = await import('./HookIsolation')

const Body = () => null
const chat: Chat = { id: 'c1', source: 'dashboard', createdAt: '2026-12-18T00:00:00Z' }

describe('ChatSlotHooksBridge stage tabs', () => {
  it('reports each useShows answer as it changes, and false once the bridge unmounts', () => {
    let flip: (v: boolean) => void = () => {}
    tabs.splice(0, tabs.length, {
      id: 'late',
      label: 'Late',
      Icon: Body,
      Body,
      useShows: () => {
        const [v, set] = useState(false)
        flip = set
        return v
      },
    })
    tabs.push({ id: 'pure', label: 'Pure', Icon: Body, Body, shows: () => true })
    const onTabShows = vi.fn()
    const { unmount, rerender } = render(<ChatSlotHooksBridge props={{ chat, sessionKey: '' }} onTabShows={onTabShows} />)
    expect(onTabShows.mock.calls).toEqual([['late', false]])
    rerender(<ChatSlotHooksBridge props={{ chat, sessionKey: '' }} onTabShows={onTabShows} />)
    act(() => flip(true))
    rerender(<ChatSlotHooksBridge props={{ chat, sessionKey: '' }} onTabShows={onTabShows} />)
    expect(onTabShows).toHaveBeenLastCalledWith('late', true)
    unmount()
    expect(onTabShows).toHaveBeenLastCalledWith('late', false)
    expect(onTabShows.mock.calls.some(([id]) => id === 'pure')).toBe(false)
  })
})
