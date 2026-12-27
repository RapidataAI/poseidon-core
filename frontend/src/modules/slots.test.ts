import { describe, expect, it, vi } from 'vitest'
import '@/modules/install'
import { QueryClient } from '@tanstack/react-query'
import { renderHook } from '@testing-library/react'
import { MODULES } from './registry'
import {
  agentContributions,
  bootContributors,
  contributors,
  credentialContributions,
  featuresChanged,
  hasPullRequestStageTab,
  moduleEnabled,
  resolveModuleInboxHref,
  shellSlot,
  useChatPatch,
  useModuleEnabled,
} from './slots'
import type { ChatSlotProps, Contributor } from './types'

describe('shell slots', () => {
  const Overlay = () => null
  const on: Contributor = { id: 'confetti', ShellOverlay: Overlay, boot: vi.fn() }
  const quiet: Contributor = { id: 'quiet' }

  it('lists each contributor\'s component under its id', () => {
    expect(shellSlot('ShellOverlay', [quiet, on])).toEqual([{ id: 'confetti', Component: Overlay }])
    expect(shellSlot('BrandBadge', [quiet, on])).toEqual([])
  })

  it('boots only the contributors it is given', () => {
    bootContributors([quiet])
    expect(on.boot).not.toHaveBeenCalled()
    bootContributors([quiet, on])
    expect(on.boot).toHaveBeenCalledOnce()
  })

  it('isolates a throwing boot hook and still boots later contributors', () => {
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    const after = vi.fn()
    const broken: Contributor = {
      id: 'broken-mod',
      boot: () => {
        throw new Error('boom')
      },
    }
    const next: Contributor = { id: 'healthy-mod', boot: after }
    expect(() => bootContributors([broken, next])).not.toThrow()
    expect(after).toHaveBeenCalledOnce()
    expect(errSpy).toHaveBeenCalledWith('[poseidon] module "broken-mod" boot failed', expect.any(Error))
    errSpy.mockRestore()
  })
})

describe('moduleEnabled', () => {
  it('is true for an enabled module, false for one switched off here or unknown', () => {
    expect(renderHook(() => useModuleEnabled('dump')).result.current).toBe(true)
    expect(moduleEnabled('splits')).toBe(true)
    expect(moduleEnabled('no-such-module')).toBe(false)
    expect(moduleEnabled('dump', MODULES.filter((m) => m.id !== 'dump'))).toBe(false)
  })
})

describe('featuresChanged', () => {
  const invalidated = (from = contributors()) => {
    const qc = new QueryClient()
    const spy = vi.spyOn(qc, 'invalidateQueries')
    featuresChanged(qc, from)
    return spy.mock.calls.map(([filters]) => filters?.queryKey)
  }

  it('refreshes what an enabled module declares, and nothing of one that is off', () => {
    const tasks: Contributor = { id: 'tasks', featureQueries: [['tasks'], ['task', 'current']] }
    const quiet: Contributor = { id: 'quiet' }
    expect(invalidated([quiet, tasks])).toEqual([['sessions'], ['tasks'], ['task', 'current']])
    expect(invalidated([])).toEqual([['sessions']])
  })
})

describe('agent slots', () => {
  const Slot = () => null
  const agents = { harnesses: [], providers: [] }
  const acme: Contributor = { id: 'acme', agents, credentials: [{ id: 'acme', order: 50, Slot }] }

  it('read only the contributors they are given', () => {
    expect(agentContributions([{ id: 'quiet' }, acme])).toEqual([agents])
    expect(credentialContributions([acme]).map((s) => s.id)).toEqual(['acme'])
    expect(agentContributions([])).toEqual([])
  })

  it('detects pull-request stage tabs and resolves module inbox hrefs without hardcoded module ids', () => {
    const plainTab: Contributor = {
      id: 'device',
      stageTabs: [{ id: 'device', label: 'Device', Icon: Slot, shows: () => true, Body: Slot }],
    }
    const prTab: Contributor = {
      id: 'review',
      stageTabs: [{ id: 'changes', label: 'Changes', Icon: Slot, shows: () => true, Body: Slot, handlesPullRequests: true }],
      resolveInboxHref: (it) => (it.kind === 'draft_pr' ? { href: '/chat/v?view=changes', external: false } : undefined),
    }
    expect(hasPullRequestStageTab([plainTab])).toBe(false)
    expect(hasPullRequestStageTab([plainTab, prTab])).toBe(true)
    expect(resolveModuleInboxHref({ kind: 'draft_pr' }, [plainTab])).toBeUndefined()
    expect(resolveModuleInboxHref({ kind: 'draft_pr' }, [plainTab, prTab])).toEqual({
      href: '/chat/v?view=changes',
      external: false,
    })
  })
})

describe('chat hook slots', () => {
  it('memoizes useChatPatch across renders when contributors return stable callbacks', () => {
    const p1 = (c: ChatSlotProps['chat']) => c
    const p2 = (c: ChatSlotProps['chat']) => ({ ...c, title: `${c.title ?? ''}!` })
    const list: Contributor[] = [
      { id: 'a', useChatPatch: () => p1 },
      { id: 'b', useChatPatch: () => p2 },
    ]
    const empty = renderHook(() => useChatPatch([]))
    const firstEmpty = empty.result.current
    empty.rerender()
    expect(empty.result.current).toBe(firstEmpty)

    const composed = renderHook(() => useChatPatch(list))
    const firstComposed = composed.result.current
    composed.rerender()
    expect(composed.result.current).toBe(firstComposed)
    expect(firstComposed({ id: 'c1', source: 'dashboard', title: 'hi', createdAt: '' }).title).toBe('hi!')
  })
})
