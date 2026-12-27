---
name: daily-recap
description: Summarise the user's past sessions and the PRs they shipped. Use for "daily recap", "what did I do yesterday" or "read my past N chats".
---

# Daily recap

Summarise the sessions the user worked in during a window and what came out of them. You need one listing and,
when the code host's CLI is set up, PR times. Don't clone repos or query databases.

- **List with `chats=1`.** Plain `/agent/vessels` only knows vessels that still exist, so older sessions are missing from it.
- **Count sessions by distinct `vessel`.** A vessel can host several chats, and each repeats all of the vessel's PRs.
- **A PR's `state` is today's, not the window's.** A PR merged this morning shows as merged in yesterday's recap.
- **Say "shipped" only where a PR is merged.** The listing tells you a session's title and PRs, not what happened in it.
- **A session without a PR is not a failure.** Investigations and reviews produce none, and a session that pushed to
  someone else's PR shows none. Say what the title says it worked on.

## Steps

1. Pick the window in UTC and state it in the reply. "Daily recap" or no window means yesterday 00:00 to today
   00:00; "last week" means the last 7 days until now.
2. Fetch the chats active in the window and group their PRs by vessel:

   ```bash
   SINCE=2026-04-21T00:00:00Z UNTIL=2026-04-22T00:00:00Z
   poseidon-api "/agent/vessels?chats=1&active=1&since=$SINCE&until=$UNTIL&limit=1000" > /tmp/recap.json
   jq 'group_by(if (.vessel // "") != "" then .vessel else .id end)
     | map(.[0] + {prs: (map((.prs // [])[]) | unique_by([.provider, .repo, .number]))})' /tmp/recap.json > /tmp/sessions.json
   ```

   A row is `{id, vessel, title, created, lastActivity, status, current, prs}`, and a PR is
   `{provider, repo, number, state, draft, url}`. An empty `state` counts as open. `status: archived` means the user
   removed the chat from the sidebar; its work still counts.
3. For the PRs you report, read the times with `gh pr view <url> --json createdAt,mergedAt` when `gh` works, and keep
   merges inside the window apart from later ones. Otherwise say the states are current ones.
4. For a weekly recap, a PR merged in the window from a chat that was idle all window is missing. Find those by
   listing without a window and checking merge times.

## Write it

People read this on a phone, so keep it short:

- Lead: `**Daily recap for <POSEIDON_USER_NAME> — <window>** (N sessions, k merged, k still open).` With no sessions,
  say so and stop.
- One bullet per session: `- **<title>** — <HH:MM UTC>. [open](${POSEIDON_SESSION_URL%/*}/<vessel>)`, then its PRs as
  `[owner/repo#123](<url>) merged`. Add `started <date>` when it began before the window, and group by day past ten sessions.
- End with the PRs that are still open as their own list, since those are what the user can act on.

## Listing past chats

"Read my last 50 chats" uses the same listing without a window:

```bash
poseidon-api '/agent/vessels?chats=1&limit=50&offset=0' \
  | jq -r '.[] | select(.current | not) | [.id, .vessel, .lastActivity, .status, .title] | @tsv'
poseidon-api "/agent/session/<id>/transcript?limit=50"      # reads one, archived ones included
```

`limit` is at most 1000. Without `active=1`, `since` and `until` filter on creation time. The listing holds only chats
the user owns, not ones shared with them.
