# Poseidon

Poseidon runs engineering agents on vessels; people steer them through chats and review their work through comments.

## Chats

**Main chat**:
The chat that owns a piece of work: its branch, its PRs and its documents.
_Avoid_: main thread, parent chat

**Fork**:
A sibling chat on the same vessel and disk that continues a copy of another chat's transcript.
_Avoid_: clone, branch

**Thread**:
One comment and the replies under it, on something a module shows (a PR's diff, a document). Core's `threads` module stores them; the module that opens a thread draws it.
_Avoid_: conversation, discussion

**Background chat**:
A top-level chat a module spawned for nobody to watch (`SpawnChat.Taint`): listed and searchable, never an ask, no push; the sidebar's Background section holds it.
_Avoid_: hidden chat, quiet chat

**Unlisted chat**:
A chat that opens for the same people as the chat it came from but appears in no list; reached only by a link.
_Avoid_: hidden chat, private chat

## Vessels

The dashboard names a vessel's state plainly: **Running**, **Sleeping**, **Failed**, as the API, the CRD and the code do. A module may reword these lines (`defineModule({ wording })`, `frontend/src/lib/wording.ts`).

**Sleeping**:
A vessel whose pod was slept after its idle timeout; its next message wakes it (`Sleeping`).
_Avoid_: docked, stopped

**Out of memory**:
A vessel whose pod was killed for memory: it reached its own limit, or its node was full.
_Avoid_: capsized, OOM

**Expired**:
A vessel whose pod and workspace retention removed; **Restore** brings its chat back.
_Avoid_: shipwrecked, reaped, salvage

**Fleet**:
The vessels a decomposition spawned under one vessel, its **Flagship**.
_Avoid_: subchats, children, parent
