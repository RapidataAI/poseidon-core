# The harness boundary — design

Status: **every harness is a module; core keeps the seams.** `pkg/harness` carries the capability
vocabulary and the neutral pane and protocol machinery, never a harness. Claude Code is the `claude`
module in this repository (`gateway/modules/claude`, `frontend/src/modules/claude`, `gateway/modules/claude/image`), and
OpenCode is the `openrouter` module ([opencode-harness](./opencode-harness.md)); every other harness (Codex, say) is
an out-of-tree module in its own module repository, documented there. `gateway/modules/harnessnames_test.go` fails a harness id named
anywhere else in core. Harnesses report through the in-pod event stream
([harness-contract](./harness-contract.md#the-event-stream)), without token streaming.

Poseidon was welded to Claude Code in three places, and all three exist for the
same reason:

| Coupling layer | What we depended on | Why it exists |
| --- | --- | --- |
| TUI keystroke protocol | readiness glyphs, the paste-collapse chip string, composer wrap geometry, clear-key semantics, bracketed paste | Claude Code exposes no way to deliver a prompt except keystrokes |
| Hook event bus | 9 hook events (`SessionStart`, `PreToolUse`, `PostToolUse`, `UserPromptSubmit`, `Notification`, `Stop`, `StopFailure`, `SubagentStart`, `SubagentStop`) → the scripts in `gateway/modules/claude/settings/hooks.json`: activity, status line, PR linking, chat notify, dashboard questions, tool logging, boot metrics | the only lifecycle signal the harness offers |
| Transcript as a data structure | `projects/<cwd-slug>/<session>.jsonl`, discovery-by-scanning, `transcript_uuid` anchors | the only readable record of what the agent said |

Read the right-hand column: these are not three integration surfaces, they are
three workarounds for one absence. That is what makes a second harness a smaller
job than it looks — provided the second harness has a protocol, and provided we
do not encode the workarounds into the interface.

## The seven capabilities

`pkg/harness` defines the boundary by **capability**, not by mechanism, and makes
"not supported natively" a declared state with a documented fallback rather than
a surprise found in production. Each adapter declares all seven; Claude Code's column shows the
pane path every `harness.Pane` adapter shares.

| # | Capability | Claude Code (pane) | A protocol harness | Mandatory? |
| --- | --- | --- | --- | --- |
| 1 | Readiness — can the agent accept work | grep the pane for `❯` / "bypass permissions" | its daemon's own probe (`ProtocolSpec.Ready`) | no |
| 2a | Deliver — get the prompt in | `tmux load-buffer` + `paste-buffer` + Enter | its deliver helper (`ProtocolSpec.Deliver`) | no (pane mode is always available) |
| 2b | Confirm — prove it entered the conversation | the `UserPromptSubmit` hook's marker, then a PVC receipt | its helper reads the conversation back by id, then the same PVC receipt | **yes** |
| 3 | Observe — turn lifecycle, per-tool activity | 9 hook events → `poseidon-event` (`gateway/modules/claude/settings/hooks.json`) | `poseidon-event`, from a shim in its harness directory | no |
| 4 | Transcript — read back what was said | tail `projects/<slug>/*.jsonl` | `turn.started` / `turn.ended` through `poseidon-event` | no |
| 5 | Resume — survive sleep/wake on the PVC | `claude --continue` | its own resume, per workdir, state on the PVC | **yes** |
| 6 | Ask — put a question to a human and **end the turn** | `PreToolUse` hook intercepts and denies | the CLI's blocking question tool off, so the model asks in its reply | **yes** |
| 7 | Configure — model, effort, instructions, skills, MCP, plan mode | `render-settings`, `render-mcp`, `--model`/`--effort` | its directory's `render-mcp` / `render-settings`, or `AGENTS.md` | **yes** |

`harness.Validate` enforces the mandatory four at test time, so an unintegrable
harness fails the day its adapter is written rather than the day someone's plan
approval is lost.

Two things are **not** per-harness choices:

- **The tmux session and a full TUI pane are unconditional.** Every vessel
  pre-spawns a tmux session and ttyd serves it to the browser. A harness gets to be the *pane occupant*.
  Whatever it offers over a socket is additional to the pane, never a
  replacement: the pane is how we diagnose a wedged session.
- **The shape of Ask.** Turn-ending, never blocking. A question to a human can
  sit for days, and the pod is *designed* to be deleted while it waits. A harness
  that can only hold an open request while it waits is the harder case, not the
  easier one.

What does vary is the **delivery mode**:

### Control actions are scripts, not capabilities

Interrupt, plan approval, compaction and session-kill are one-shot scripts on the
`Harness` interface rather than declared capabilities: each is best-effort, each
rides the same PVC receipt guard a delivery does, and none is ever retried — a
replayed control action lands in a conversation that has moved on.

Compaction is the one worth naming, because it is the first control action a
*user-facing button* fires blind. The dashboard's Compact button posts
`POST /api/sessions/{id}/compact`, the gateway queues a `QueuedPrompt.Compact`
marker, and the operator drains it through `CompactScript` — so no surface ever
types a `/compact` that only one CLI understands. Two implementations
cover every harness: `paneHarness.CompactScript` (`pkg/harness/pane.go`) takes the
paste-and-verify path (the slash menu it opens eats a blind Enter), while
`protocolHarness.CompactScript` takes literal keystrokes into the pane, whose CLI is
a client of the daemon that holds the session.

## Delivery: Poseidon owns correctness

Confirmation is deliberately split from delivery. Pasting into a pane is
reliable; proving the paste landed by reading the screen is not — and neither is
an exit code, which is the trap a protocol harness invites. A command can succeed
and the pod can be deleted before that fact reaches the Vessel CR.

So each `status.pendingPrompts[]` entry carries an explicit state:

```
Pending ──deliver──▶ Submitted ──confirm──▶ Observed ──▶ dequeued
                         │
                         └── not confirmed ──▶ deliver again (bounded by attempts)
```

Three properties carry the design:

1. **`Submitted` is written before the exec.** A crash mid-delivery leaves a
   record that we tried, which is what lets the next reconcile ask what happened
   instead of pasting again.
2. **A retry decides from a read, never from the exit code.** `ConfirmScript`
   answers "did entry `<id>` enter the conversation?" from state that outlives the
   pod. For a pane harness that is a receipt on the PVC, written only on the
   verified-submit path; for a protocol harness it is its helper's read of the conversation.
3. **The entry leaves the queue at `Observed`, and at no earlier point.** A
   command that accepted a prompt is not the same fact as a prompt that entered
   the conversation, and re-delivering after the latter double-posts into
   someone's chat.

`Completed` (the turn ended) is defined but not yet written: it is for the
activity signal, never a dequeue gate — a turn that errors has still consumed its
prompt and must not be re-sent.

### Recovery, per crash boundary

The operator is level-triggered, so "recovery" is just what the next reconcile
does.

| Crash point | State on disk | Next reconcile | Risk |
| --- | --- | --- | --- |
| Before the exec | `Pending` | deliver | none |
| After the exec returns 0, before the CR write | `Submitted` | read the receipt → `Observed`, else deliver | none while the receipt outlives the pod |
| After `Submitted`, before `Observed` | `Submitted` | same read; re-deliver only on a negative | a genuinely lost prompt stalls until attempts are exhausted, then surfaces as "needs you" with the whole entry kept on the chat (`VesselChat.Undelivered`) for its Resend (`POST /api/sessions/{id}/resend`) to requeue as it was |
| After `Observed`, before the dequeue | `Observed` | dequeue (idempotent) | none |
| Pod deleted (sleep) at any point | whatever reached etcd | wake, then the rows above | none beyond them |
| The session never opens (agent exited, or readiness still failing `maxReadinessWait` after the pod's start) | any | the operator fails the pod (`agentExited`, `readinessExpired`); the queue stays for the next wake, which only a stamp newer than the failure triggers | none: the chat reads "Vessel failed" instead of a pod held awake forever |
| The receipt cannot be written (full PVC) | `Observed`, written by the operator instead | dequeue | none, unless the operator also dies before that write |

The receipt's durability is the load-bearing detail: **it must be exactly as
durable as the conversation it attests to.** A container-local marker is not —
a pod that sleeps mid-delivery comes back with the prompt in its conversation and
no record that it got there, and the retry pastes a second copy. The conversation
lives on the PVC, so the receipt does too
(`${DATA_DIR:-/data}/.poseidon/delivered/<entry-id>`).

An entry with no id cannot be confirmed after the fact, and falls back to
deciding from the exit code for that entry alone. The gateway mints ids, so this
is legacy-only.

**A receipt that cannot be written is not a delivery that did not happen.** The
write sits on the script's success path, so reaching it and failing means the
prompt is in the conversation and only the bookkeeping is gone. The guard says so
with its own exit code (`harness.ReceiptUnwritableExit`) and the operator
dequeues the entry, recording `Observed` on the CR before the tail commit —
etcd standing in for the file it could not write. Retrying instead is how a
single approval turn landed in one agent's TUI eight times over and its sender
was still told it had never been sent: a vessel filling its PVC is routine, and
ext4 reserves the last 5% for root while the agent runs unprivileged, so `touch`
fails there while the paste and the submit hook — both on the container
overlay — keep working. The missing receipt then makes the confirming read
answer "no", so every attempt pasted again until the cap gave up.


## Pinning the harnesses

Claude Code never ships in `poseidon-platform` (enforced by `.github/workflows/ci.yml`); each org image
pins it (`examples/org/image/Dockerfile`, bumped by Renovate's `harness` rule in `renovate.json`). The
OpenCode CLI (MIT) is pinned in `gateway/modules/openrouter/image/Dockerfile` and ships in
`poseidon-core-module-openrouter`. An out-of-tree harness's module pins its own CLI. Pinning is what makes re-verification enforceable: an
unpinned harness moves whenever the image happens to be rebuilt, so there is no PR to hang the check on and
no way to revert a release that breaks delivery. The `harness` rule attaches that checklist to the PR body.
Only a major waits for a reviewer: minors and patches merge on green CI, which proves the binary installs,
not that delivery works — so the checklist is where to look first when delivery breaks, and the pin is what
gets reverted.

## Where the code is

| Piece | Location |
| --- | --- |
| Capability vocabulary, `Harness`, the registry, `Validate`, `Install`, `UserOnlyEnv` | `pkg/harness/harness.go` |
| `harness.Pane` / `harness.Protocol`, sessions, receipts, pane injection, launch/respawn, the shared tmux helpers (`BaseSession`, `SessionTarget`, `PaneTarget`, `ComposerScrollback`, `KeysScript`, `ShQuote`) | `pkg/harness/pane.go`, `pkg/harness/session.go` |
| Claude Code adapter — every glyph, chip, key and path; fork/rewind marks; credential repair | `gateway/modules/claude/operator/` |
| Delivery state machine, `decidePrompt`, the drain loop | `operator/internal/controller/cli_inject.go` |
| `QueuedPrompt.State` and its enum, `spec.harness`, `spec.provider` | `api/v1alpha1/vessel_types.go` |
| Gateway descriptors (pairing, defaults, fork caps, tool names, stores, reserved env) | each module's `Manifest.Harnesses`, read through `gateway/internal/agents` |
| Adding a harness — module descriptor, operator adapter, directory (docs/design/harness-contract.md) | `pkg/harness`, `operator/run` |
| In-pod harness directories — `harness.json` (`harness.Manifest`, `harness.LintDir`), `boot`, `render-mcp`, `render-settings`, `title` | each module's `image/harnesses/<id>/`, `pkg/harness/manifest.go`, `vessel/poseidon-harness.sh`, `cmd/poseidon-init/harnessdir.go` |
| MCP — `mcp/<id>.yaml` → the servers a harness's `render-mcp` writes in its own format | `pkg/mcpspec`, `cmd/poseidon-init/mcpconfig.go`, Claude's `.mcp.json` in `gateway/modules/claude/settings` |

### MCP is per-harness

Each CLI reads its own MCP file, in its own format, so core writes none: `poseidon-init` selects the
servers from the pinned packs' `mcp/<id>.yaml` (which servers exist is decided once, in the packs) and hands
them, as `mcpspec.Server` JSON, to the running harness's `render-mcp`. Claude's writes `.mcp.json` at the
workspace root through `poseidon-claude render-mcp`. Two properties are load-bearing for every renderer:
**credentials stay off the PVC** (a header names `${VAR}`, resolved from the live environment), and a daemon
that never re-reads its MCP map starts *after* the render, or it serves every session an MCP-less tool list.

## What comes next

- **Token streaming**: a `message.delta` event on the event stream.
- **Per-model spend visibility.** Nothing yet reports what a session actually spent.
- **Evaluation** of cost and quality on real work before any widening.
