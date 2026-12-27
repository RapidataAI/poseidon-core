import { describe, expect, it, vi } from 'vitest'
import { renderHook } from '@testing-library/react'
import { FileText } from 'lucide-react'
import { defineModule } from '@/modules/types'
import { groupBadge, useNavBadges } from './navBadges'

vi.mock('@/api/hooks', () => {
  const empty = () => ({ data: undefined })
  return {
    useUser: empty,
    useInbox: empty,
  }
})

vi.mock('@/modules/registry', () => ({
  enabledModules: () => [
    defineModule({
      id: 'requests',
      title: 'Requests',
      routes: [],
      navTabs: [
        { id: 'requests', label: 'Requests', path: '/requests', icon: FileText, match: ['/requests'], group: 'work', badge: () => ({ count: 3 }) },
        { id: 'quiet', label: 'Quiet', path: '/quiet', icon: FileText, match: ['/quiet'], group: 'work' },
        {
          id: 'gates',
          label: 'Gates',
          path: '/gates',
          icon: FileText,
          match: ['/gates'],
          group: 'ops',
          badge: () => ({ count: 4, highlight: true }),
          groupBadge: () => ({ count: 1, highlight: true }),
        },
        {
          id: 'runs',
          label: 'Runs',
          path: '/runs',
          icon: FileText,
          match: ['/runs'],
          group: 'inbox',
          badge: () => ({ count: 1, highlight: true }),
          groupBadge: () => ({ highlight: true }),
        },
      ],
    }),
  ],
}))

describe('useNavBadges', () => {
  it('shows the count a module tab reports, and none for a tab without one', () => {
    const { result } = renderHook(() => useNavBadges())
    expect(result.current.tabs.requests).toEqual({ count: 3 })
    expect(result.current.tabs).not.toHaveProperty('quiet')
    expect(result.current.tabs).not.toHaveProperty('notes')
    expect(result.current.tabs.inbox).toEqual({ count: 0, highlight: false })
  })

  it("adds what a module tab says waits on the viewer to its group's badge, and only then counts the tab for it", () => {
    const { result } = renderHook(() => useNavBadges())
    expect(result.current.tabs.gates).toEqual({ count: 4, highlight: true })
    expect(groupBadge(result.current, [{ id: 'gates' }, { id: 'quiet' }])).toEqual({ count: 1, highlight: true })
    expect(groupBadge(result.current, [{ id: 'quiet' }])).toEqual({})
  })

  it("lights a group with a module tab's group badge and keeps the group's own count", () => {
    const { result } = renderHook(() => useNavBadges())
    expect(result.current.tabs.runs).toEqual({ count: 1, highlight: true })
    expect(groupBadge(result.current, [{ id: 'inbox' }, { id: 'runs' }])).toEqual({ count: 0, highlight: true })
    expect(groupBadge(result.current, [{ id: 'inbox' }]).highlight).toBeFalsy()
  })
})
