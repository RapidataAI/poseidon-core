# Design: Feature Orchestration

How Poseidon decomposes multi-repo or multi-part work into a recursive tree of
Vessels, rolls tracked work-state up the tree, auto-approves small splits within
a per-feature budget, and lets vessels report up or message sibling roots.

Code: `gateway/modules/splits/`, `gateway/internal/vessel/workstate.go`,
`gateway/internal/vessel/tree.go`, `gateway/internal/prlink/`,
`packs/modules/splits/skills/decompose-feature/SKILL.md`.

## 1. The recursive node model

There is no separate "conductor" vs "worker" resource type. Every node is a
`Vessel` that chooses to **do the work itself** (producing a branch + PR in one
repo — a leaf) or **decompose and delegate** (proposing subtasks via
`POST /agent/spawn` — a conductor). Each child faces the same choice
recursively.

```
Root vessel: "introduce a payment system"
├─ do it myself  → produces one PR             (a leaf)
└─ decompose     → propose subtasks, spawn children (a conductor)
                   each child faces the same choice recursively
```

Tree backstops live in `gateway/modules/splits/tree.go`:
- `MaxFeatureDepth = 6` and `MaxFeatureNodes = 50` (defined in `tree.go`,
  enforced in `spawn.go`) bound the tree against runaway recursion and
  cycle/ancestor bugs.
- Small splits within `AutoApproveMaxDepth = 3` and `AutoApproveMaxNodes = 5`
  spawn immediately without waiting for a human (below); anything outside the
  auto-approve rules parks for human approval.

## 2. Two state axes (CR vs Postgres)

Pod liveliness and tracked work-state are orthogonal axes with separate owners
and stores (there is no `Feature` CRD, and neither `workState` nor `pr` lives on
the `Vessel` CR):

| Axis | Values | Store | Owner |
| --- | --- | --- | --- |
| **Infra phase** (`status.phase`) | `Running \| Sleeping \| Failed` (`api/v1alpha1/vessel_types.go`, `VesselPhase`) | `Vessel` CR | operator reconciler (`operator/internal/controller/vessel_controller.go`) |
| **Work-state** (`vessels.work_state`) | `building \| review \| done \| cancelled` (NULL for a plain conversation; `moduleapi.WorkState` also defines `todo` for external board cards) | Postgres `vessels` table (read by modules via `public.work_v`) | gateway (`gateway/internal/vessel/workstate.go` + `prlink` + `splits`) |

A node can be `Sleeping` (infra) while its work is `review` (PR open, waiting on
review). Live turn activity (`busy | idle | waiting`) is a third, hook-owned
axis; see [chat.md](./chat.md).

### State roll-up

A conductor's work-state is folded over its non-detached children in
`gateway/modules/splits/rollup.go`:

- `building` while any child is not yet `done`
- `done` when all children are `done`

Roll-up alone is passive: it moves a sleeping conductor's work-state without
waking it. On a node's **own** edge into `done`, `splits/rollup.go` wakes **that
node** (`source: report-up`) with its PRs' final state and asks it to report up
with `POST /agent/message` (target `parent`). A derived roll-up or manual human
move wakes nobody — so one PR merge asks one node to report, not every ancestor
up to the root.

## 3. Event model

Work-state transitions come from three sources:

| Leg | Direction | Role |
| --- | --- | --- |
| **Agent hooks & callbacks** | pod → gateway | harness events (`poseidon-event`, `cmd/poseidon-init/event.go`) run `vessel/poseidon-pr-hook.sh` after each tool call; its `/agent/pr` and `/agent/pr/open` calls link PRs (`gateway/internal/prlink/`) and move a leaf `building → review`; `/agent/spawn` and `/agent/message` (`gateway/modules/splits/module.go`) manage the tree. |
| **VCS events** | VCS provider → gateway | VCS provider modules (core's `github`, or a deployment's own) publish PR opened/merged/closed, review, and CI events over `pkg/vcsbus`, moving sleeping leaves to `done` and triggering roll-up. |
| **Postgres + Vessel CR** | durable store | Postgres (`vessels`, `chats`, `splits.*`) is the system of record for tracked work and tree lineage; the `Vessel` CR holds pod spec and live phase/activity. |

## 4. Spawning and approval (`gateway/modules/splits`)

`POST /agent/spawn` takes a list of subtasks (repo, one-line goal, optional seed
prompt, optional `detached`, optional `model`/`effort`/`machine`). The gateway
sets lineage server-side from the calling vessel's bearer token so an agent
cannot forge `parent` or `feature` links.

When a split cannot auto-approve (below), it parks as a pending proposal
surfaced in the proposing chat (`proposal` session overlay in
`gateway/modules/splits/overlay.go`) and the owner's Inbox, decided via
`POST /api/sessions/{id}/decomposition` (`gateway/modules/splits/action.go`):

- **Per-event, just-in-time.** Each level proposes its own breakdown after
  spinning up; the human can edit goals, drop subtasks, or adjust models/effort
  before approving.
- **Per-subtask agent selection.** Each row of the approval card carries the
  model picker (the harnesses and providers declared by enabled modules — core
  ships `claude`, while non-Claude harnesses from `pkg/harness` are enabled by
  external modules). An untouched row inherits the flagship's effective agent at
  spawn time (`vessel.ResolveChildAgent` in `gateway/internal/vessel/tree.go`),
  so a mid-chat model or effort switch on the parent carries into children. The
  triple is validated for every subtask *before* any child spawns.
- **Only the owner approves.** Children run on the owner's credentials and are shared with nobody, so a
  collaborator on the proposing vessel can reject a split but not approve or edit one.
- **One decider.** Both dashboard approvals and auto-approved splits drive
  `splits.Decider` (`gateway/modules/splits/decide.go`), spawning children
  through core's `Spawner` (`SpawnRequest.From`).

## 5. Completion reports and detached roots

- **A finished child tells its parent; Poseidon does not tell it for it.** On a
  node's own edge into `done`, `splits/rollup.go` wakes the **child** (source
  `report-up`) with its PRs' final state and points it at `/agent/message`
  (`target: "parent"`). One concise report from the node that did the work
  replaces dumping raw seed prompts into the parent. Derived work-state changes
  (`Derived: true`) wake nobody, while the column still rolls all the way up.
- **A child that stops before its first turn ends is the one report Poseidon sends.**
  When a child is seen asleep or failed with its opening prompt unfinished and
  nothing queued to wake it, `splits/stall.go` injects one notice into the
  parent (relay `child-stalled`), claimed once per child by
  `splits.proposed_subtasks.stall_noticed_at`.
- **An agent can spawn a root, not only a child: `detached`.** A subtask marked
  `detached: true` spawns a top-level root (no `SpawnChat.ParentVessel`) with no parent
  lineage: the report-up nudge, conductor roll-up, and `/agent/message`'s
  `parent` sentinel ignore detached rows so unrelated work (a flaky CI job or a
  bug noticed in another repo) never blocks the parent's `done` state. Detached
  subtasks always wait for human approval because they join no tree budget; tree
  caps (`MaxFeatureDepth`, `MaxFeatureNodes`) count only non-detached subtasks.
  Agent-facing docs: `packs/modules/splits/skills/decompose-feature/SKILL.md`.

## 6. A small split spawns without a human

- **Per-feature lifetime budget.** A split whose children sit within
  `splits.AutoApproveMaxDepth` (`3`) and keep the feature within
  `splits.AutoApproveMaxNodes` (`5`) auto-spawned vessels spawns straight from
  `/agent/spawn` through `splits.Decider` (`Decision.Auto`). The budget is per
  feature over its lifetime (deleting an auto-spawned vessel frees nothing).
  `splits.AutoApproveRefusal` holds the rule; the response's `gated` field
  returns the refusal reason to the agent.
- **Human budget extensions.** An approval card's stepper can grant the feature
  up to `splits.MaxAutoGrant` additional auto-approved children
  (`splits.decompositions.auto_grant`). A grant never lifts depth, model/effort,
  or `detached` rules.
- **Unattended, a child may not outrank its parent.** A subtask pinning a
  different model, an effort higher than its parent's, a non-standard machine
  profile, or `detached: true` always waits for a human.
- **Recorded in Postgres.** Auto decisions record `splits.decompositions.auto`
  before spawning the first child so partial failures still count toward spend.
  The flagship's chat receives a `spawn.auto` action note naming the fleet vessels, and
  the agent learns their names directly from the `/agent/spawn` response (no
  `decomposition` turn is sent). Auto-approval runs as the vessel's owner and
  requires their `CapLaunchWork`.

## 7. Messaging another chat of the same owner

`POST /agent/message` also reaches a chat outside the caller's feature tree when
both the chat's author and its vessel's owner are the caller's owner (inside one
tree the one-hop parent/direct-child rule stands). The injected prompt (relay
and chat origin `peer`) names the sending chat — vessel name, or `cht_…` for an
extra chat — which is both the `/agent/session/{id}/transcript` the receiver
reads and the `target` it replies to. Peer messages touch no work-state.

## 8. Live view and port exposure

- **Live view:** replies stream per chat into the dashboard over SSE
  ([chat.md](./chat.md)), and the browser terminal (ttyd) attaches to the
  vessel's tmux session.
- **Exposed dev ports:** `spec.exposedPorts[]` (`operator/internal/controller/exposure.go`)
  publishes per-vessel HTTPS subdomains, or raw TCP ports on the vessel's own address (`packs/platform/skills/expose-dev-stack/SKILL.md`;
  ports 8931 and 8930 are reserved for a `code` editor an org image may run and the `browser`
  module's `recording` server), and each vessel
  can run a DinD sidecar (`DOCKER_HOST=tcp://127.0.0.1:2375`) and clone multiple
  repos (`spec.repos[]` in `api/v1alpha1/vessel_types.go`).
