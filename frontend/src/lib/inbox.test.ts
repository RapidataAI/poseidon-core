import { describe, expect, it } from 'vitest'
import type { InboxResponse } from '@/api/types'
import type { Contributor, InboxContribution } from '@/modules/types'
import { INBOX_BUCKETS, inboxItemHref, inboxKeys, inboxSections, presentSections } from './inbox'

const widgets: InboxContribution = {
  kind: 'widget',
  key: 'widgets',
  order: 55,
  label: 'Widgets',
  colorVar: 'var(--status-waiting)',
  empty: 'No widgets',
  itemKey: (it) => `widget:${it.title}`,
}

const response = (buckets: Record<string, Record<string, unknown>[] | null>): InboxResponse =>
  ({ owner: 'me@x', buckets: buckets as InboxResponse['buckets'], counts: {} })

describe('inbox sections', () => {
  it('merges a module section in by its order', () => {
    const keys = inboxSections([widgets]).map((s) => s.key)
    expect(keys.slice(keys.indexOf('questions'), keys.indexOf('questions') + 3)).toEqual(['questions', 'widgets', 'blocked'])
  })

  it('shows a section only while the response carries its key, even null', () => {
    const shown = presentSections(response({ questions: null, widgets: [] }), inboxSections([widgets]))
    expect(shown.map((s) => s.key)).toEqual(['questions', 'widgets'])
    expect(presentSections(response({ questions: [] }), inboxSections([widgets])).map((s) => s.key)).toEqual(['questions'])
  })

  it('keeps every row identity the seen-tracking stored before', () => {
    const inbox = response({
      draftPrs: [{ kind: 'draft_pr', repo: 'o/r', number: 3 }],
      blocked: [{ kind: 'blocked', vessel: 'session-a' }],
      accessRequests: [{ kind: 'access_request', chatId: 'c1', author: 'bob@x' }],
    })
    expect(inboxKeys(inbox).sort()).toEqual(['access:c1:bob@x', 'draft_pr:o/r#3', 'session-a'].sort())
    expect(inboxKeys(response({ widgets: [{ kind: 'widget', title: 'w' }] }), inboxSections([widgets]))).toEqual(['widget:w'])
  })

  it('delegates draft_pr hrefs to a module resolver and falls back to the external url without one', () => {
    const draftSection = INBOX_BUCKETS.find((b) => b.kind === 'draft_pr')!
    const draft = { kind: 'draft_pr', vessel: 'session-a', repo: 'o/r', number: 7, url: 'https://vcs.example/o/r/pull/7' }
    expect(inboxItemHref(draftSection, draft, [])).toEqual({ href: 'https://vcs.example/o/r/pull/7', external: true })
    expect(inboxItemHref(draftSection, { ...draft, url: undefined }, [])).toEqual({ href: '/chat/session-a', external: false })
    expect(inboxItemHref(draftSection, { ...draft, url: 'javascript:alert(1)' }, [])).toEqual({ href: '/chat/session-a', external: false })

    const prModule: Contributor = {
      id: 'alpha',
      resolveInboxHref: (it) =>
        it.kind === 'draft_pr' && it.vessel && it.repo && it.number
          ? { href: `/chat/${it.vessel}?view=changes&pr=${encodeURIComponent(`${it.repo}#${it.number}`)}`, external: false }
          : undefined,
    }
    expect(inboxItemHref(draftSection, draft, [prModule])).toEqual({
      href: '/chat/session-a?view=changes&pr=o%2Fr%237',
      external: false,
    })
  })

  it('lets a module section href return either an in-app route or an external url', () => {
    const reviewSection: InboxContribution = {
      ...widgets,
      kind: 'review_request',
      key: 'reviewRequests',
      href: (it) => (it.repo && it.number ? `/inbox/pr/${it.repo}/${it.number}` : it.url),
    }
    expect(inboxItemHref(reviewSection, { kind: 'review_request', repo: 'o/r', number: 5 }, [])).toEqual({
      href: '/inbox/pr/o/r/5',
      external: false,
    })
    expect(inboxItemHref(reviewSection, { kind: 'review_request', url: 'https://vcs.example/pr/5' }, [])).toEqual({
      href: 'https://vcs.example/pr/5',
      external: true,
    })
  })
})
