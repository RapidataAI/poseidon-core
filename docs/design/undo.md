# Undo, not confirm

**An action a person can fat-finger shows its result at once, offers Undo for five seconds,
and reaches the server only when that window closes.** It never asks `window.confirm` first.

## Why

A confirm interrupts every click to catch the rare wrong one, and people learn to click
through it. Undo costs nothing on the right click and catches the wrong one. Precedent: Aza
Raskin, *Never Use a Warning When You Mean Undo* (A List Apart, 2007); Gmail's archive and
Undo send.

**Wait, then send** rather than send, then reverse:

- Undo needs no inverse endpoint, so it also covers what the server cannot take back (a delete).
- Nothing downstream ever sees the mistake: no sync, agent, notification or other viewer
  acts on a decision that lived for two seconds.
- The cost is a five-second delay before others see the change, and a commit that can fail once the
  person has moved on (point 8).

## How

`frontend/src/lib/pendingAction.ts`, `frontend/src/components/UndoToast.tsx`.

1. **`actLater(kind, ids, label, commit)`** starts the window. `label` is the toast's text,
   past tense ("Ignored Alex P. · Gmail"). `commit` runs after `UNDO_MS`, or on `pagehide`.
2. **The screen draws it as done at once.** Every view of those records reads
   `usePendingIds(kind)` and draws them in their new state: hidden, moved, re-counted. This
   overlays at render instead of writing the query cache, so a poll or refetch inside the window
   cannot bring the row back.
3. **The ids stay drawn as done until `commit`'s promise settles.** Return the request and
   its invalidation from `commit`, or the row flickers back between the request and the refetch.
   A record that is gone for good is also dropped from the cache there (`useRemoveChatsLater`): another
   invalidation can cancel the refetch you wait for.
4. **Every action has its own window and its own Undo.** Ten quick ignores are ten rows, each
   undone alone, plus Undo all. `undoAction({ id })` drops the open action holding `id`, which
   lets an "Un-ignore" button undo inside the window and call the server after it.
5. **Looking holds the clock.** A mouse over the card, or a touch on it until the next touch
   elsewhere, pauses every window (`holdActions`), so reading the list never loses an action. Holds are
   counted per holder: the clock runs again only once the last one lets go or unmounts.
6. **One card, on every page.** `LayoutHost` mounts `UndoToast` beside the layout: bottom-right
   on desktop, full width above the tab bar on a phone, one row per action with a countdown
   ring. An action started on one page can be undone after navigating away. `z` (the `undo`
   command) undoes the newest. A surface that draws its own Undo for an action (a pending row or panel in the
   Share dialog) claims that action's ids with `useInlineUndo` while it is drawn, and holds the clock like the card;
   the card leaves only those actions out.

7. **An action that makes something links to it afterwards.** Its `commit` calls `notify` (`frontend/src/lib/notice.ts`)
   once the request lands, and the card shows the link for ten seconds. It never navigates by itself: by then the
   person is on the next row.

8. **A commit that rejects says so in the card,** on whatever page the person is by then, and the row stays until
   dismissed. Let the error through; catch it only where the screen shows it itself.

## When a confirm stays

- The action is wanted **now**, and a delay is the bug: restarting a pod or a machine.
- The text tells the person something they need before acting, not "are you sure". Spending money
  is not that on its own: nothing is spent until the window closes, so Approve on a write-run or
  MCP change uses the undo tray, with the cost next to the button.
- The write is checked against a revision and its failure needs the dialog that made it: publishing
  a pack file (a 409 offers "Load newest").
- It rewinds an agent's conversation: Retry from a message says what is not rolled back.

## Kinds

| kind | Action | Drawn as done in |
|---|---|---|
| `chat.delete` | Delete a chat, or remove a shared one from your list (and its sub-chats) | the chat list |
| `chat.done`, `chat.reopen` | Mark as done / Reopen: row, `x`, the selection bar, the chat drawer | `useSidebar` and `useChat`, so every view of a chat |
| `inbox.clear` | Every Inbox row action: Clear, Done, Share, Decline, Approve | the Inbox page and its total |
| `<module>.delete` (a module's own, e.g. `whiteboard.delete`) | Delete from its page | the module's list hook (`usePendingIds` in its `select`) |
| `memory.delete` | Delete a personal memory file | the Memory panel |
| `wallpaper.remove` | Remove one of your own Glass wallpapers | the Wallpaper picker and the Glass backdrop (`useCustomWallpapers`) |
| `run.approve` | Approve (& run) a write-run | the card, which collapses to "Approved run #N" with its own Undo |
| `mcp.approve` | Approve & apply an MCP change set | the card, which waits as "Applying…" |

A list hook leaves pending records out with `usePendingIds(kind)` and sends after the window with
`actLater`, both in `frontend/src/lib/pendingAction.ts`.
