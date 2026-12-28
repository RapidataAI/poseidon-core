# Chat — state, unread, finishing and reply streaming

What a chat *is* in the dashboard, the state it carries, how its records relate
in Postgres, and how replies stream live to the browser. Read this before
changing the Chat view, `gateway/internal/chatstore/`, `gateway/internal/chatstate/`,
`gateway/internal/chathub/`, `gateway/modules/claude/image/libexec/poseidon-chat-stream.sh`, `/agent/chat/stream`,
or `GET /api/chats/{id}/stream`.

## Three lean, orthogonal state axes — no frontend collapsing

A vessel's state is split across three enums that each answer a different question,
and each is trimmed to the values something sets *and* a surface shows differently
(so the dashboard never folds a richer set into a smaller one):

- **Phase** (infra/pod, operator-owned, `api/v1alpha1/vessel_types.go`) — `Running | Sleeping | Failed`
  (retention deletes the CR rather than parking it in a terminal phase).
- **WorkState** (tracked-work stage, gateway-owned, Postgres `vessels.work_state`
  — NULL for a plain conversation).
  `vessels.work_state` holds `building | review | done | cancelled` (`moduleapi.WorkState`
  also defines `todo` for external board cards with no started vessel). A *started*
  vessel is always `building` (there is no `planning` stage).
- **Activity** (live turn, hook-owned) — `busy | idle | waiting`.

Two things are *derived*, never stored as stages, so they survive a pod sleeping:
**"needs you"** (`needsYou` in `frontend/src/lib/sessions.ts` — `activity==waiting`
∪ pending questions ∪ module overlays like a pending decomposition proposal or
parked write run ∪ a closed-unmerged PR ∪ `Failed`) and **"merged"** (computed
from the PR set). Work-state derivation lives in `gateway/internal/vessel/workstate.go`
+ `gateway/internal/prlink`.

## The dashboard is chat-first

One shell, one sidebar: a persistent left rail (brand → New chat → search → the
caller's chats grouped by day/state, each with an agent · state · age line) plus
a `stage` showing the **conversation** (or a module's page). The conversation has
a slim header (one live status pill + an on-demand context drawer) and a two-deck
composer — the prompt field over one control row carrying the model picker and
attach, because model and reasoning effort are the only settings a running vessel
still honours while branch, PR and state live in the transcript above.

Both composers share one `ModelPicker` (a harness rail, provider tabs per harness,
a character line per model, an effort ladder, and a ★ shortlist of favorite
configurations surfaced as one-tap chips on the new-chat composer); the new-chat
composer wears it as a header band over the field. **Every surface that spawns a
vessel picks its agent the same way**: `lib/useLaunchTarget` owns the
harness/model/effort selection (pinned defaults and fallbacks off a harness or
backend this account cannot launch). A launch surface reads pinned defaults one-way —
only the composer's "Set as default" writes them. **Build/Plan is not a composer
choice** — a dashboard chat always launches in build mode.

### Split stage (up to four live chats)

Up to four chats can be on screen at once, VS Code style. The docked set lives in
`frontend/src/lib/splitChat.ts` — an ordered per-device list — and is desktop-only
(`CHAT_SPLIT_MIN_WIDTH = 1024px` in `frontend/src/lib/splitChat.ts`: below it
two live conversations don't fit legibly, so the stage renders the routed chat
alone and keeps the docks for when the window widens). A docked pane is the same
`ChatConversation` minus the stage's other views (Terminal, module stage tabs),
trading them for collapse-to-a-rail, swap and close controls.

Three ways to dock a chat:
1. **Drag** a sidebar chat row onto a pane's right half.
2. **"Open to the side"** from that chat's context menu.
3. **Pin-to-view** in the routed chat's own header, which docks *itself* so the
   next chat opened lands beside it instead of replacing it (`ChatPage` never
   panes the routed chat against itself, and pin is offered only while under the
   four-pane cap).

Deciding which stored dock id matches the chat in the URL (a route param can be a
legacy row UUID while a stored dock holds the canonical `chatRouteId`) goes
through `chatRefMatches` in `frontend/src/lib/chat.ts`.

Light/dark theming follows the system preference with a manual toggle. The
dashboard is a **React + Vite + TypeScript SPA** in `frontend/` (Tailwind +
shadcn/ui, TanStack Query, React Router) built into `gateway/internal/web/dist`
and embedded via `//go:embed all:dist` (`gateway/internal/web/static.go`).

## Unread is per-reader, and the trigger is the end of a turn

A sidebar chat goes unread (bold + a pip) when the agent *finishes responding* —
the `idle`/`waiting` transition in `gateway/internal/agentapi/activity.go`, not
each streamed message — which stamps `chats.last_agent_turn_at`. Acknowledgement
is personal and lives in `chat_members.read_at` (one row per chat and reader), so
`unread` is the comparison of the two and a shared chat is unread for exactly
those who haven't opened it. Opening the conversation acknowledges it
(`POST /api/chats/{id}/read`); the row's menu can forget the marker again
(`DELETE`, "Mark as unread"). Marking the open chat unread keeps the reader in it:
`frontend/src/lib/unreadHold.ts` holds the marker until they leave, so the
acknowledge fires only when they come back.

## A conversation is finished on its own axis, not a board's

`chats.completed_at` is the chat's own open/done flag, author-owned like rename
(`POST`/`DELETE /api/chats/{id}/complete`), and is the only thing "Mark as done"
writes. A chat's state reads only that flag, never `vessels.work_state`: moving
tracked work to `done` leaves the chat where it was unless a module explicitly
closes it.

Core publishes every PR state it records on a chat as `PRRecorded` so optional
out-of-tree modules can react. A module may also keep per-reader chat state of its own (pins,
snoozes, auto-done) in its own schema; without one, chats sit directly in their derived state's
sidebar section.

Every list of chats reads `GET /api/sidebar` (other screens read its cached rows through
`useChatRows`, else `GET /api/chats/{id}`); it attaches `live` (phase,
activity, open questions, module overlays) or `hostGone` when the Vessel CR no
longer exists. No Postgres column caches pod phase or live activity — those stay
operator-owned on the CR so copies never go stale.

## One state per chat, decided in the gateway

`GET /api/sidebar` serves each chat's `state`, `stateReason` and, while waiting,
`waitingOn`, decided once by `chatstate.Derive` (`gateway/internal/chatstate`)
after `attachLive`. The row dot/line, tab dot and header all draw it; the sidebar's
rules place it (below). In priority order:

1. **you**: an ask (an open question, a plan to review, a split to approve) or a
   write a module holds for approval (an overlay with `Pending`), on the chat or
   any chat nested under it. It outranks Done.
2. **working**: a turn running in the chat or under it, or subagents / background
   work outliving the turn; stale after 30 minutes without a heartbeat.
3. **done**: its own `chats.completed_at` flag.
4. **you** again: the vessel failed (`Failed`), or every PR closed unmerged by
   someone other than its owner (the owner's own close records the dismissal).
   A review requested from the reader comes next, then a review requesting changes on the reader's own PR
   that no reviewer was asked to look at again (`PRViewerRole.ChangesRequested`).
5. **waiting**: a PR the chat opened is still open and out of draft (below).
6. **open**: everything else.

## The sidebar is placed by rules

`GET /api/sidebar?tab=&rows=&tz=&locate=&expand=` places **every** chat the reader's list holds (no
window): facts per chat, then layered rule files, then sections paged by the server. `pkg/sidebarrules`
is the language (parser, resolver, evaluator; syntax in its `platform.rules` and tests).

- **Facts** are typed and viewer-scoped. Core's: `state`, `done`, `touched`, `title`, `source`, `shared`,
  `children`, `taint`, `pr.open`/`pr.merged`/`pr.repo`; `state` is `chatstate.Derive`'s, from every live
  input and the fleet roll-up. A module adds its own through `ChatOverlay.Facts`; placement reads every state input for every chat, and only
  the returned rows are encoded.
- **Layers** resolve platform (embedded) → each running module's (`ChatOverlay.Sidebar`: it only adds
  sections, may pick renderers, and may protect them to pick ahead of Needs you or right after the asks) → org (`gateway.sidebar.orgRules`, mounted as a file, read at
  boot) → personal (`sidebar_rules`, `GET`/`PUT /api/sidebar/rules`, Settings › Sidebar, 16 KiB cap; a
  dry `PUT ?dry=1` previews; an agent reads and saves its owner's layer through `/agent/sidebar/rules`, only from
  the owner's own chat and never on a shared vessel). A bad line skips only its own section; warnings come back with the sidebar.
- **Needs you** is `let needs_you = state = "you"`. A later layer only widens it
  (`let needs_you = needs_you or …`), the one let a layer may redefine; the let is read at match time, so Needs you and Asks waiting over
  2 weeks both see every layer's triggers. A module's ahead sections, Needs you, the old asks and a
  module's behind sections pick first; a later layer may only tune or move them.
- **Background** holds tainted chats: a module spawns a top-level chat nobody watches with `SpawnChat.Taint`
  (`chats.taint`, a kind such as `crm-research`), the listed-but-quiet sibling of `Unlisted`. It opens by link and
  in search, sends no push (`TurnEnd.Unlisted`), and core's `background` section picks it ahead of Needs you
  (`PlatformLayer`), so it is never an ask. The platform hides the section; a later layer turns it on with
  `show` (and off again with `hide`), which only a section picking ahead of Needs you accepts.
  A tab counts only what a drawn section holds, and a chat whose parent a hidden section holds is a root
  of its own, so a background run's split still shows.
- **Paging has no cursor**: the client sends how many rows each section holds (`rows`), every poll
  returns that prefix, `locate` raises it to reach the open chat. A closed section ships its header and
  total only: the client names the folded-by-default sections it has open (`open`, `*` while filtering)
  and the open-by-default ones it closed (`shut`); placement still covers every chat. Groups do the same
  (`gopen`/`gshut`, `<section>:<key>`; a section's first group starts open, the rest closed), and a closed
  group ships its label and count. A row's `live` carries only what the row draws; the rest stays on
  `GET /api/chats/{id}` and the session reads. The response has an ETag, so an unchanged poll is a 304,
  and the dashboard paints the last sidebar it saw (per person, size-capped) before the first read. Sub-chats come from the same set, 50 per
  root unless `expand`ed; a chat a renderer lays out (a pin) is a root even under a listed parent.
- **Tabs** are part of the rules (All / Mine / Shared by default); a tab filters before roots are picked.

While the reader points at the list, every row keeps its section and its place (`lib/sidebarHold`), so nothing
moves the row about to be clicked: a chat that changes state only changes its dot, and a new one waits. The
reader's own actions (done, snooze, pin, delete, a drag, opening a section) still show at once. The list
catches up when the pointer leaves, or after 10 s without moving. The owner's own next turn re-opens a closed chat (an agent reply or injected relay does
not).

## Waiting

A chat is **waiting** while a PR it opened is open and out of draft, and nothing
above outranks it: a reviewer has to approve and someone has to merge. Requested changes end the wait until
someone re-requests the review. A draft is
its owner's to mark ready, so it stays Open. Only facts the gateway holds put a
chat here. An ask put to the owner (`AskUserQuestion`, a plan, a split) outranks
the wait so it sits in Needs you; a question asked only in prose moves nothing.

## A chat logs what its agent did

Every tool call an agent makes lands in `chat_tool_events` so the transcript can
show "What I did" under each turn. Every harness's `tool.finished` event reaches
`poseidon-event`, which keeps a truncated digest of the call and its duration
(timed from the matching `tool.started` `id` when the CLI reports none) and POSTs it
to `/agent/events` detached, off the agent's critical path. The gateway summarizes each call into a
verb, target, result, optional `summary` (from shell tool descriptions), and
bounded `detail` (`gateway/internal/tooluse`), scrubs secrets, stores it against
the chat, and sends a `tool` frame on the chat's SSE stream. The dashboard reads
`GET /api/chats/{id}/tools?after=<id>` and loads details on demand via
`GET /api/chats/{id}/tools/{n}`. Anyone who may read the transcript may read the
tool log; archiving a chat keeps its tool events in Postgres alongside the transcript. A plan recorded via `TodoWrite` /
`update_plan` logs as a `Plan` step; a human question is not logged here because
it renders as its own card.

*(Out-of-tree extension: a module's Stop hook can post reply suggestions through
the harness directory's `suggest`.)*

## Fork and retry

A fork is another chat session on the **same vessel and disk**
(`POST /api/chats/{id}/fork`), a sibling of the chat it came from; Claude resumes
the parent's transcript with `--fork-session`, cut at `fromSeq` when given, under
`CLAUDE_CODE_RESUME_SOURCE_ALIVE` so it leaves the parent's background tasks, workflow runs and
crons to the parent instead of restoring them as orphans of an ended session. Retry
(`POST /api/chats/{id}/rewind`) cuts a chat in place at one of the user's
messages: later messages get `rewound_at` and drop out of reads, and the session
restarts at the cut on its next delivery (files on disk are not rolled back).
Both are Claude-only and require write access (`gateChat`); a viewer forks into a
vessel of their own instead.

A module forks through `Chats().Fork` instead: the fork nests **under** the chat
it came from and may be **unlisted** (`chats.unlisted`), appearing in no list,
search or push and opening only by link.

## Where the records touch each other

Core stores durable conversation and tracked-work state in Postgres (`chats`,
`chat_members`, `messages`, `chat_tool_events`, `vessels`), while live pod
lifecycle stays on the `Vessel` CR:

- **chat ⟷ vessel** — `chats.vessel` records the hosting vessel name (matching
  `vessels.name`), and `chats.external_key` carries the vessel name for a plain
  dashboard chat or the per-chat session key (`chat-…` or `cht_…`) for an extra
  or forked session on a shared vessel. `chatstore.ResolveTarget` maps
  `(source, external_key, vessel)` into `(vessel, pane)` for a chat whose vessel may be gone.
- **chat ⟷ its live state** — the Vessel CR names its own chat in `spec.chat`, and every chat's live
  state (turn, waiting reason, usage limit, model and effort override, fork, rewind, end) sits in
  `status.chats[chat id]`, whose `session` is the chat's pane. Everything above the CR addresses a chat
  by id; only the operator (which tmux session) and hook ingress (`Vessel.ChatOfSession`: which chat a
  reporting pane runs) read panes. The base pane, `""`, is always `spec.chat`'s, so the vessel's own chat
  has an entry before anything is recorded for it. The queues (`pendingPrompts`, `pendingQuestions`,
  `pendingRetitles`) stay one FIFO per vessel whose items name their pane.
- **chat ⟷ readers** — `chat_members` holds per-reader access roles (collaborator
  vs viewer), `read_at` acknowledgements, and pending `access_requested_at` asks.
  Sharing, unsharing or transferring cascades down a chat's same-author tree
  (`UpsertChatShareTree`, `DeleteChatShareTree`), and newly spawned fleet vessels
  inherit their flagship's shares (`InheritParentChatShares`). A share, unshare or visibility write
  on an unlisted chat lands on its listed same-author ancestor (`chatstore.ShareTarget`), whose
  recipient list also counts rows held on its unlisted descendants. Posting makes a collaborator only in
  a channel thread (`source <> 'dashboard'`), so removing a dashboard share always revokes it.
  Migration 000154 turned every earlier dashboard-chat poster into a collaborator share from the author.
  A transfer leaves the previous author an editor through a share the new author gave (`ShareChatWithPreviousAuthor`).
- **vessel ⟷ tracked work** — `vessels.work_state` is NULL for a plain
  conversation and non-NULL once tracked (`building | review | done | cancelled`).
  Module SQL reads tracked work through the read-only `public.work_v` view
  (never joining `vessels` directly).
- **vessel outlives its CR** — retention deletes the `Vessel` CR and PVC after
  the idle retention window, while the `chats`, `messages` and `vessels` rows
  remain in Postgres (`hostGone: true` in `GET /api/sidebar`) and archived
  transcripts live in the `transcripts` module's bucket for Restore.
- **archiving (soft delete)** — core never hard-deletes a `chats` row (`messages.chat_id`
  has no `ON DELETE CASCADE`). `DELETE /api/chats/{id}` (`deleteChat` →
  `ArchiveChatTreeForOwner`) soft-deletes the chat and its same-author
  decomposition subtree by setting `chats.status = 'archived'`, preserving
  `messages`, `chat_tool_events`, and `chat_members` rows for the audit record;
  then untracks dedicated vessels' work (`deleteChatFeatures`) and tears down
  each backing host per `chatstore.ResolveTarget` (deleting the `Vessel` CR for
  a primary chat or killing just the session on a shared vessel). When called by
  a non-author recipient, `DELETE /api/chats/{id}` only dismisses their share
  (`RemoveChatShareForRecipient`) and leaves the owner's chat and host untouched.

## Reply streaming

Dashboard chat replies are pushed to the browser **per chat** as the agent writes
them, rather than waiting for a poll.

### Invariants

1. **Additive, never a replacement.** Postgres `messages` rows remain the durable
   record, and `/api/chats/{id}/messages` stays the initial load and fallback. SSE
   is an acceleration layer: if streaming fails, polling still renders the chat.
   `chatStream` answers `503`/`409` for a non-streamable chat so `EventSource`
   stops instead of looping.
2. **Per-chat isolation.** One vessel can host several chats, each in its own tmux
   session with its own transcript. Every relayed message carries its session key,
   and the gateway subscribes the hub under that exact chat's key
   (`chatstore.ResolveTarget` + `streamKeyFor` in `gateway/internal/web/chats.go`),
   so sibling chats never interleave.
3. **Keep the durable write.** Every streamed reply still lands in `messages`
   (`recordDashboardReply` on `/agent/chat/stream`), so idle chats and page reloads
   render from Postgres.
4. **Shared ingestion.** `/agent/chat/stream` is the single ingestion point; any
   optional channel replier (such as an external chat-platform module) consumes
   from the same pipeline.

### Architecture — three layers

1. **Pod side** (`gateway/modules/claude/image/libexec/poseidon-chat-stream.sh`): watches the pane registry with
   `inotifywait -m` to discover session files, runs a per-file `tail -F` reader for
   newline-complete JSONL records, and POSTs each record tagged with its session
   key to `/agent/chat/stream`. Only transcripts registered by a pane's own agent
   (`poseidon-pane-register-hook.sh`) are relayed, never `claude -p` from a tool
   or hook. Because transcripts are written per assistant message/block, delivery
   is near-instant per block rather than per token.
2. **Gateway**: `/agent/chat/stream` (`gateway/internal/agentapi/chatstream.go`)
   persists the reply and publishes it to the in-process hub
   (`gateway/internal/chathub`), keyed per chat. `GET /api/chats/{id}/stream`
   (`chatStream` in `gateway/internal/web/chats.go`) serves the hub as SSE events:
   `delta`, `message-end`, `status`, and `tool`.
3. **Frontend**: `useChatStream` (`frontend/src/api/hooks.ts`) opens the
   `EventSource` for a streamable chat and renders live text; the `/messages` query
   remains the initial transcript and fallback.

### Facts worth knowing before debugging

- **`messages.content` is `{"text": …}` jsonb**; per-chat `seq` is monotonic;
  Claude's transcript JSONL lives at `${CLAUDE_CONFIG_DIR}/projects/<cwd-slug>/<id>.jsonl`.
