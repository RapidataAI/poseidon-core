import type { InboxItem, InboxResponse } from '@/api/types'
import { inboxContributions, resolveModuleInboxHref, safeCall } from '@/modules/slots'
import type { Contributor, InboxContribution } from '@/modules/types'
import { AccessRequestAction } from '@/components/inbox/AccessRequestAction'
import { packRevisionHref } from '@/lib/layers'

// Core's sections; contributed ones (modules/slots) merge in by order. Conversations are not
// surfaced here — they live in the chat list.
export const INBOX_BUCKETS: InboxContribution[] = [
  {
    kind: 'access_request',
    key: 'accessRequests',
    order: 15,
    label: 'Access requests',
    colorVar: 'var(--status-pending)',
    empty: 'No one is waiting for access to your chats',
    itemKey: (it, i) => `access:${it.chatId ?? i}:${it.author ?? ''}`,
    href: (it) => (it.chatId ? `/chat/${it.chatId}` : undefined),
    RowAction: AccessRequestAction,
  },
  {
    kind: 'pack_proposal',
    key: 'packProposals',
    order: 25,
    label: 'Pack changes to approve',
    colorVar: 'var(--status-waiting)',
    empty: 'No pack changes waiting for you',
    itemKey: (it, i) => `pack:${it.pack ?? ''}@${it.rev ?? i}`,
    href: (it) => (it.pack && it.rev ? packRevisionHref(it.pack, it.rev) : undefined),
  },
  { kind: 'question', key: 'questions', order: 50, label: 'Needs your input', colorVar: 'var(--status-waiting)', empty: 'No sessions waiting on your input' },
  { kind: 'blocked', key: 'blocked', order: 60, label: 'Blocked', colorVar: 'var(--status-failed)', empty: 'Nothing blocked' },
  { kind: 'draft_pr', key: 'draftPrs', order: 80, label: 'Drafts to review', colorVar: 'var(--status-review)', empty: 'No drafts awaiting your sign-off' },
]

// inboxSections is every section this deployment can show, in display order.
export function inboxSections(contributed: InboxContribution[] = inboxContributions()): InboxContribution[] {
  return [...INBOX_BUCKETS, ...contributed].sort((a, b) => a.order - b.order)
}

// presentSections are the ones the response carries; a module switched off sends no key.
export function presentSections(inbox: InboxResponse, sections: InboxContribution[] = inboxSections()): InboxContribution[] {
  return sections.filter((s) => Object.hasOwn(inbox.buckets, s.key))
}

// inboxTotal sums the per-bucket counts the endpoint returns — the number the
// nav tab badges.
export function inboxTotal(counts: Record<string, number>): number {
  return Object.values(counts).reduce((a, b) => a + b, 0)
}

// itemKey is a stable React key for an item within its bucket.
export function itemKey(it: InboxItem, i: number): string {
  if (it.kind === 'draft_pr') return `${it.kind}:${it.repo}#${it.number}`
  return it.vessel || `${it.kind}-${i}`
}

export function sectionItemKey(section: InboxContribution, it: InboxItem, i: number): string {
  return section.itemKey ? safeCall(section.key, 'inbox.itemKey', () => section.itemKey!(it, i), itemKey(it, i)) : itemKey(it, i)
}

// inboxKeys is the stable identity of every item currently in the inbox, across
// all buckets, using the same itemKey() identity the rows render with. It's the
// basis for "have I seen this?" tracking — we compare keys, never counts, so a
// 5→4→5 churn still flags the genuinely new item.
export function inboxKeys(inbox: InboxResponse, sections: InboxContribution[] = inboxSections()): string[] {
  const out: string[] = []
  for (const section of sections) {
    ;(inbox.buckets[section.key] ?? []).forEach((it, i) => out.push(sectionItemKey(section, it, i)))
  }
  return out
}

// hasUnseen is true when any current inbox item hasn't been acknowledged yet.
export function hasUnseen(inbox: InboxResponse, seen: ReadonlySet<string>): boolean {
  return inboxKeys(inbox).some((k) => !seen.has(k))
}

// inboxChatRoute is the route id of an item's chat: the session that raised it, else its vessel's own
// chat; undefined for an item with no vessel (a standalone review request).
export function inboxChatRoute(it: InboxItem): string | undefined {
  return it.vessel ? it.sessionKey || it.vessel : undefined
}

// inboxChatHref is an item's conversation.
export function inboxChatHref(it: InboxItem): string | undefined {
  const route = inboxChatRoute(it)
  return route ? `/chat/${route}` : undefined
}

// inboxItemHref resolves where an item opens: the section's link, a module resolver,
// an external URL for a draft PR when no PR module handles it, else the conversation.
export function inboxItemHref(
  section: InboxContribution,
  it: InboxItem,
  from?: Contributor[],
): { href?: string; external: boolean } {
  const own = section.href ? safeCall(section.key, 'inbox.href', () => section.href!(it), undefined) : undefined
  if (own) return { href: own, external: /^https?:\/\//i.test(own) }
  const resolved = resolveModuleInboxHref(it, from)
  if (resolved) return resolved
  if (it.kind === 'draft_pr') {
    if (it.url && /^https?:\/\//i.test(it.url)) return { href: it.url, external: true }
    return { href: inboxChatHref(it), external: false }
  }
  if (section.href) return { href: undefined, external: false }
  return { href: inboxChatHref(it), external: false }
}
