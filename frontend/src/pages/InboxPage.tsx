import { useEffect, useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { Check, ExternalLink, GitPullRequest, Inbox as InboxIcon, MessageSquare, X } from 'lucide-react'
import { useDismissBlocked, useDismissDraftPr, useDismissQuestion, useInbox, useSessionSummaries, useUser, useUsers } from '@/api/hooks'
import { ApiError } from '@/api/client'
import type { InboxItem } from '@/api/types'
import { inboxChatHref, inboxItemHref, inboxKeys, inboxTotal, presentSections, sectionItemKey } from '@/lib/inbox'
import { useInboxSeen } from '@/lib/inboxSeen'
import { actLater, usePendingIds } from '@/lib/pendingAction'
import { timeAgo } from '@/lib/format'
import { AccountSheet } from '@/components/AccountSheet'
import { OwnerStrip, type OwnerOption } from '@/components/shared/OwnerStrip'
import type { InboxContribution, InboxRowAction } from '@/modules/types'
import { SlotBoundary } from '@/modules/SlotBoundary'

// InboxPage is the per-person, prioritised list of everything waiting on someone:
// decomposition approvals, sessions waiting on your answer, blocked work,
// questions from chat channels, and PRs awaiting your review. It defaults to the
// signed-in user and offers an owner-switcher;
// the gateway lets only an admin view anyone else's inbox.
export function InboxPage() {
  const { data: user } = useUser()
  const { data: sessions = [] } = useSessionSummaries()
  const { data: people = [] } = useUsers()

  const [picked, setPicked] = useState<string | null>(null)
  const owner = picked ?? user?.id
  const { data: inbox, isLoading, error } = useInbox(owner, { live: true })
  const dismissBlocked = useDismissBlocked()
  const dismissQuestion = useDismissQuestion()
  const dismissDraftPr = useDismissDraftPr()
  const qc = useQueryClient()
  const clearing = usePendingIds(INBOX_CLEAR)

  // later hides the row now and runs its action after the undo window, keeping it hidden until the
  // inbox has refetched without it.
  const later = (key: string, it: InboxItem, a?: InboxRowAction): InboxRowAction | undefined =>
    a && {
      ...a,
      onClick: () =>
        actLater(INBOX_CLEAR, [key], `${PAST[a.label ?? 'Clear'] ?? a.label} “${itemTitle(it)}”`, async () => {
          await a.onClick()
          await qc.refetchQueries({ queryKey: ['inbox'] })
        }),
    }

  // Viewing your own inbox acknowledges everything currently in it, calming the
  // nav badge. Scoped to the signed-in user: the owner-switcher can show a
  // teammate's inbox, and those items aren't yours to mark seen. Re-running as
  // the data polls is a no-op unless a genuinely new item has arrived.
  const { markSeen } = useInboxSeen(user?.id)
  const viewingSelf = !!owner && owner === user?.id
  useEffect(() => {
    if (viewingSelf && inbox) markSeen(inboxKeys(inbox))
  }, [viewingSelf, inbox, markSeen])

  // Owner options for the switcher: everyone who owns a session, plus the signed-in
  // user (so you can always switch back to yourself even with no sessions).
  const owners = useMemo<OwnerOption[]>(() => {
    const m = new Map<string, OwnerOption>()
    if (user?.id) m.set(user.id, { key: user.id, name: user.name, email: user.email })
    const byId = new Map(people.map((p) => [p.id, p]))
    for (const s of sessions) {
      const key = s.ownerId
      if (!key || m.has(key)) continue
      const p = byId.get(key)
      m.set(key, { key, name: p?.name ?? '', email: p?.email ?? '' })
    }
    return [...m.values()].sort((a, b) => (a.name || a.email || '').localeCompare(b.name || b.email || ''))
  }, [sessions, people, user])

  // openAll fans a whole bucket out into background tabs — the "open all my PR
  // reviews at once" shortcut. Each open is a plain new-tab navigation off the
  // same user gesture, which browsers permit.
  function openAll(section: InboxContribution, items: InboxItem[]) {
    for (const it of items) {
      const { href } = inboxItemHref(section, it)
      if (href && /^(https?:\/\/|\/(?!\/))/i.test(href)) window.open(href, '_blank', 'noopener')
    }
  }

  // coreAction is the Clear beside a core row, on your own inbox only. A blocked one sticks
  // until the block changes, a question until a new one, a draft PR's for good.
  function coreAction(it: InboxItem): InboxRowAction | undefined {
    if (!viewingSelf || !it.vessel) return undefined
    if (it.kind === 'blocked') {
      return {
        onClick: () => dismissBlocked.mutateAsync(it.vessel!),
        pending: dismissBlocked.isPending && dismissBlocked.variables === it.vessel,
        title: 'Acknowledge this blocked session so it leaves your inbox',
      }
    }
    if (it.kind === 'question') {
      return {
        onClick: () => dismissQuestion.mutateAsync(it.vessel!),
        pending: dismissQuestion.isPending && dismissQuestion.variables === it.vessel,
        title: 'Dismiss this question so it leaves your inbox (a new question re-surfaces it)',
      }
    }
    if (it.kind === 'draft_pr' && it.repo && it.number) {
      const vars = { name: it.vessel, repo: it.repo, number: it.number }
      return {
        onClick: () => dismissDraftPr.mutateAsync(vars),
        pending:
          dismissDraftPr.isPending &&
          dismissDraftPr.variables?.repo === it.repo &&
          dismissDraftPr.variables?.number === it.number,
        title: 'Clear this draft from your inbox for good, without marking the PR ready for review',
      }
    }
    return undefined
  }

  const total = inbox ? inboxTotal(inbox.counts) - clearing.size : 0

  return (
    <div className="flex h-full flex-col">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 pb-1.5 pt-4 md:px-6">
        <h1 className="type-title text-text-strong">Inbox</h1>
        <span className="type-meta text-text-faint">
          {total} item{total === 1 ? '' : 's'}
        </span>
        <AccountSheet className="ml-auto flex-none rounded-full md:hidden" />
        <div className="hidden flex-1 md:block" />
        {/* Owner-switcher — single-select "view as": click an avatar to see that
            person's inbox; the signed-in user is the default. */}
        <OwnerStrip owners={owners} isSelected={(key) => key === owner} onPick={(key) => setPicked(key)} />
      </div>

      <div className="scroll min-h-0 flex-1 overflow-y-auto px-4 pb-10 pt-2 md:px-6">
        <div className="mx-auto flex max-w-3xl flex-col gap-5">
          {isLoading && !inbox ? (
            <p className="py-16 text-center type-body text-text-faint">Loading…</p>
          ) : error instanceof ApiError && error.status === 403 ? (
            <p className="py-16 text-center type-body text-text-faint">Only an admin can view someone else's inbox.</p>
          ) : total === 0 ? (
            <div className="flex flex-col items-center gap-2 py-20 text-center">
              <InboxIcon size={28} className="text-text-faint" />
              <p className="type-heading text-text-strong">Inbox zero</p>
              <p className="max-w-md text-balance type-ui text-text-faint">Nothing is waiting on this person.</p>
            </div>
          ) : (
            presentSections(inbox!).map((bucket) => {
              const keyed = (inbox?.buckets[bucket.key] ?? []).map((it, i) => ({ it, key: `${bucket.key}|${sectionItemKey(bucket, it, i)}` }))
              const shown = keyed.filter((k) => !clearing.has(k.key))
              const items = shown.map((k) => k.it)
              const RowAction = bucket.RowAction
              const linked = items.filter((it) => inboxItemHref(bucket, it).href).length
              return (
                <section key={bucket.key}>
                  <div className="mb-1.5 flex items-center gap-2">
                    <span className="size-[7px] flex-none rounded-full" style={{ background: bucket.colorVar }} />
                    <h2 className="type-label text-text-muted">{bucket.label}</h2>
                    {items.length > 0 && (
                      <span className="rounded-full bg-surface-inset px-1.5 py-px type-meta font-semibold text-text-faint">
                        {items.length}
                      </span>
                    )}
                    {linked > 1 && (
                      <button
                        onClick={() => openAll(bucket, items)}
                        className="ml-auto rounded px-1.5 py-px type-meta font-medium text-text-faint hover:bg-surface-hover hover:text-text-strong"
                        title="Open every item in this section in a new tab"
                      >
                        Open all
                      </button>
                    )}
                  </div>
                  {bucket.blurb && items.length > 0 && <p className="mb-2 pl-4 type-meta text-text-muted">{bucket.blurb}</p>}
                  {items.length === 0 ? (
                    <p className="pl-4 type-meta text-text-faint">{bucket.empty}</p>
                  ) : (
                    <ul className="flex flex-col gap-1">
                      {shown.map(({ it, key }) => {
                        const { href, external } = inboxItemHref(bucket, it)
                        const row = (action?: InboxRowAction, secondary?: InboxRowAction) => (
                          <InboxRow
                            key={key}
                            item={it}
                            accent={bucket.colorVar}
                            href={href}
                            external={external}
                            chatHref={external ? inboxChatHref(it) : undefined}
                            onDismiss={later(key, it, action)?.onClick}
                            dismissTitle={action?.title}
                            dismissLabel={action?.label}
                            dismissing={action?.pending}
                            secondary={later(key, it, secondary)}
                          />
                        )
                        if (RowAction) {
                          return (
                            <SlotBoundary key={key} moduleId={bucket.key} slot="InboxRowAction" resetKey={key} fallback={row(coreAction(it))}>
                              <RowAction item={it} viewingSelf={viewingSelf}>
                                {row}
                              </RowAction>
                            </SlotBoundary>
                          )
                        }
                        return row(coreAction(it))
                      })}
                    </ul>
                  )}
                </section>
              )
            })
          )}
        </div>
      </div>
    </div>
  )
}

const INBOX_CLEAR = 'inbox.clear'
const PAST: Record<string, string> = { Clear: 'Cleared', Done: 'Done:', Share: 'Shared', Decline: 'Declined', Approve: 'Approved', Dismiss: 'Dismissed' }

function itemTitle(it: InboxItem): string {
  return it.title || (it.repo ? `${it.repo}#${it.number}` : it.vessel) || 'Untitled'
}

function InboxRow({
  item,
  accent,
  href,
  external,
  chatHref,
  onDismiss,
  dismissTitle,
  dismissLabel = 'Clear',
  dismissing,
  secondary,
}: {
  item: InboxItem
  accent: string
  href?: string
  external: boolean
  // When set, adds a "Chat" action beside an external PR row to jump to its session.
  chatHref?: string
  onDismiss?: () => unknown
  dismissTitle?: string
  dismissLabel?: string
  dismissing?: boolean
  secondary?: InboxRowAction
}) {
  const isReview = item.kind === 'review_request'
  const isDraftPr = item.kind === 'draft_pr'
  const isPR = isReview || isDraftPr
  const title = itemTitle(item)
  const className = 'flex min-w-0 flex-1 basis-60 items-center gap-3 rounded-lg px-3 py-2.5 text-left'
  const body = (
    <>
      <span className="flex-none text-text-faint">
        {isPR ? (
          <GitPullRequest size={15} />
        ) : (
          <span className="block size-[7px] rounded-full" style={{ background: accent }} />
        )}
      </span>
      <span className="min-w-0 flex-1">
        <span className="block truncate type-body font-medium text-text-strong">{title}</span>
        <span className="mt-0.5 flex items-center gap-2 type-meta proportional-nums text-text-faint">
          {isReview ? (
            <span className="truncate type-code">
              {item.repo}#{item.number}
              {item.author ? ` · @${item.author}` : ''}
            </span>
          ) : isDraftPr ? (
            <>
              {item.reason && <span className="truncate">{item.reason}</span>}
              <span className="truncate type-code text-text-faint/80">{item.repo}#{item.number}</span>
            </>
          ) : (
            <>
              {item.reason && <span className="truncate">{item.reason}</span>}
              {item.vessel && <span className="truncate type-code text-text-faint/80">{item.vessel}</span>}
            </>
          )}
        </span>
      </span>
      {item.updatedAt && <span className="flex-none type-meta text-text-faint">{timeAgo(item.updatedAt)}</span>}
      {isPR && <ExternalLink size={13} className="flex-none text-text-faint opacity-0 group-hover:opacity-100" />}
    </>
  )
  // Real anchors preserve native middle/cmd-click; missing href degrades to a span.
  return (
    <li className="group flex flex-wrap items-center rounded-lg border border-border-hairline bg-surface-panel hover:border-border-focus hover:bg-surface-hover">
      {href ? (
        external ? (
          <a href={href} target="_blank" rel="noopener noreferrer" className={className}>
            {body}
          </a>
        ) : (
          <Link to={href} className={className}>
            {body}
          </Link>
        )
      ) : (
        <span className={className}>{body}</span>
      )}
      {/* Beside the anchor, not inside it: a button or link in an anchor is invalid. */}
      {(chatHref || onDismiss || secondary) && (
        <span className="ml-auto flex flex-none items-center gap-1 py-1 pr-2">
          {chatHref && (
            <Link
              to={chatHref}
              title="Open this session's chat"
              className="flex items-center gap-1 rounded px-1.5 py-1 type-meta font-medium text-text-faint hover:bg-surface-hover hover:text-text-strong"
            >
              <MessageSquare size={13} />
              Chat
            </Link>
          )}
          {secondary && (
            <button
              type="button"
              onClick={() => secondary.onClick()}
              disabled={secondary.pending}
              title={secondary.title}
              className="flex items-center gap-1 rounded px-1.5 py-1 type-meta font-medium text-text-faint hover:bg-surface-hover hover:text-text-strong disabled:opacity-50"
            >
              <X size={13} />
              {secondary.label ?? 'Clear'}
            </button>
          )}
          {onDismiss && (
            <button
              type="button"
              onClick={() => onDismiss()}
              disabled={dismissing}
              title={dismissTitle}
              className="flex items-center gap-1 rounded px-1.5 py-1 type-meta font-medium text-text-faint hover:bg-surface-hover hover:text-text-strong disabled:opacity-50"
            >
              <Check size={13} />
              {dismissLabel}
            </button>
          )}
        </span>
      )}
    </li>
  )
}
