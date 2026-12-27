# Dashboard Questions — answer the agent without opening the terminal

`POSEIDON_DASHBOARD_QUESTIONS=1` is set on every vessel (`operator/internal/controller/vessel_pods.go`).

## Problem

When a cli-mode agent calls `AskUserQuestion` (or `ExitPlanMode`) it blocks
until the human answers. The dashboard *surfaces* that it's blocked and *what* it's
asking — the harness's `turn.waiting` event carries the question text to
`POST /agent/events` (`WaitNotice` in `gateway/internal/agentapi/notify.go`), which records it on
the asking chat's `status.chats[id].waitingReason`, and
`ChatConversation.tsx` renders it under an "Awaiting your input" badge.

The waiting notice alone is not enough to answer from the dashboard:

1. **It drops the structured options.** It only carries
   `questions[].question` joined into one string. The
   `options`, `header`, and `multiSelect` of `AskUserQuestion` never leave the
   pod, so the frontend can only show prose — not buttons.
2. **The reply path fights the TUI.** A typed reply goes through
   `EnqueuePrompt` → `Status.PendingPrompts` → the operator pastes it into tmux
   (`operator/internal/controller/cli_inject.go`). But `AskUserQuestion` is an
   interactive *selector*, not a text prompt — a pasted string doesn't cleanly
   pick an option. Without more, a person would have to use the terminal to
   drive the selector.

## How it works: intercept the native tool, ask-and-stop, answer wakes the vessel

Don't route the question through the TUI, don't keep a process blocked, **and
don't replace the tool** — keep the native `AskUserQuestion` so 100% of the
model's trained asking behavior (when to ask, how to structure options) carries
over. On every vessel:

- **Keep `AskUserQuestion` enabled and intercept it with a `PreToolUse` hook**
  (matcher `AskUserQuestion`). The hook receives the complete `tool_input`
  (verified: `questions[]` with `header`/`multiSelect`/`options[]` of
  `label`/`description`), POSTs it to `POST /agent/question`, and **denies** the
  call with a reason the model sees: _"Your question was posted to the user's
  dashboard. Do not call AskUserQuestion again — end your turn; you'll be resumed
  with the user's answer as a new message."_ The agent **ends its turn**.
- The pod sleeps on the normal idle timeout, like any idle cli vessel.
- The gateway records the question on the Vessel CR status. The frontend renders
  real option buttons; clicking POSTs the answer back.
- On answer, the gateway **formats it as a follow-up prompt and enqueues it via
  the existing `EnqueuePrompt` path** (`Status.PendingPrompts` + stamp
  `LastActivityTime`). That **wakes the pod**, the tmux wrapper relaunches
  `claude --continue` (conversation persisted on the PVC via `CLI_RESUME_SENTINEL`
  in `vessel/entrypoint.sh`), and the operator pastes the answer into
  the resumed session as the agent's next user turn.

We **intercept rather than replace** because (verified against the Claude Code
hook/permission docs): a `PreToolUse` hook gets the full structured input and its
deny reason is fed back to the model, but hooks **cannot fabricate a success
result**, and an MCP tool is always namespaced `mcp__server__tool` — so it could
never be named `AskUserQuestion` and would lose the native name/description the
model is tuned on. Keeping the built-in tool and denying it is the
highest-fidelity option available.

### Why this is the right model

This is the **"sleep + wake, not pause/resume"** principle ([vessel-runtime](./vessel-runtime.md)) applied
literally. The whole cli-mode lifecycle is already *deliver a prompt → agent
works → agent stops (idle) → pod sleeps → a new prompt wakes it against the same
PVC*. A question is just the agent stopping and asking; the answer is just the
next prompt. So the answer leg **reuses the proven follow-up-prompt machinery
verbatim** (the same path chat follow-ups and posted GitHub reviews already take)
— no keep-warm hack, no long-lived blocking process to lose, no answer-polling
endpoint. The CR status carries the *question* (so the frontend can render
buttons); the *answer* rides the existing prompt queue.

The one soft contract: after its `AskUserQuestion` is denied, the agent must end
its turn rather than re-ask or keep working. The deny reason instructs it to. In
practice an agent that asks a question has nothing else to do, so it stops — and
if it re-asks, server-side dedup (don't append a duplicate pending question for
the same session + content) keeps it harmless; repeated denials make the model
give up. The answer arrives later either way, and shows up as a real turn in the
chat transcript, which is more transparent than a hidden tool result.

**Scope v1 to `AskUserQuestion`.** `ExitPlanMode` is not a multiple-choice
question and is entangled with the permission-mode transition; it keeps today's
notify + terminal path. A fast-follow can route plan approval as a two-option
question, but the actual plan-mode exit still needs the native tool, so it's out
of scope here.

## Enablement — every vessel, decided in the operator, no spec field

The operator sets `POSEIDON_DASHBOARD_QUESTIONS=1` unconditionally on every vessel pod
(`operator/internal/controller/vessel_pods.go`, verified across all harness goldens
in `operator/internal/controller/testdata/harness-golden/`). There is no per-user gate,
no spec field, and no toggle.

How each harness consumes the flag depends on its native Ask mechanism (see
[harness-boundary](./harness-boundary.md)):

- **Claude Code:** its renderer (`gateway/modules/claude/settings`) reads the agent config's `dashboardQuestions`
  and wires its generated `hooks.json`, whose `PreToolUse` hands `poseidon-event tool.started` the call; for
  `AskUserQuestion` it runs `poseidon-question-hook.sh` and prints the refusal Claude's hook output carries.
- **Another harness** (an out-of-tree module): receives the env var and either hands its own question
  tool to `poseidon-event` as an `AskUserQuestion` `tool.started` (answering it so the turn ends) or asks
  in its reply, as its module documents.

**Why the decision lives in the operator and there is no spec field.** Enablement is
pod-global — one harness settings file shared by every tmux
session in the pod — so it cannot differ between two chats in the same pod. No
`spec.dashboardQuestions` field, no gateway gate, no create-path threading.

The gateway endpoints and the frontend are unconditional. They handle `/agent/question`
traffic and `pendingQuestions` state for any pod whose hook or plugin posts them, scoped by
`sessionKey` on each `pendingQuestions` entry on `status`.

## Data model — one new CRD *status* field (no spec change)

`api/v1alpha1/vessel_types.go` — **status only**. Enablement is operator-derived
(above), so the spec is untouched. The field carries the per-chat question
state, which must live on the CR so it survives the pod sleeping:

`VesselStatus` carries (beside `chats`):

```go
// pendingQuestions holds the AskUserQuestion prompts a dashboardQuestions vessel
// is waiting on, for the chat view to render as answerable buttons. One entry per
// asking session (keyed by ID; its pane names the chat that asked). The
// PreToolUse intercept hook appends via POST /agent/question; the answer endpoint
// removes the entry and delivers the answer as a follow-up prompt (PendingPrompts),
// which wakes the pod. Empty when no question is pending.
// +optional
PendingQuestions []VesselPendingQuestion `json:"pendingQuestions,omitempty"`
```

New types (mirroring Claude's `AskUserQuestion` input shape). No answer struct on
status — the answer is delivered as a prompt, and answering removes the entry:

```go
type VesselPendingQuestion struct {
    ID         string           `json:"id"`
    SessionKey string           `json:"sessionKey,omitempty"`
    Questions  []VesselQuestion `json:"questions"`
    AskedAt    metav1.Time      `json:"askedAt,omitempty"`
}
type VesselQuestion struct {
    Question    string                 `json:"question"`
    Header      string                 `json:"header,omitempty"`
    MultiSelect bool                   `json:"multiSelect,omitempty"`
    Options     []VesselQuestionOption `json:"options,omitempty"`
}
type VesselQuestionOption struct {
    Label       string `json:"label"`
    Description string `json:"description,omitempty"`
    Preview     string `json:"preview,omitempty"`
}
```

`preview` is AskUserQuestion's own per-option markdown. An ask that carries one
renders one question per tab with the focused option's preview beside the
options; without one the card stays stacked. The hook refuses a preview over
4 KB or 16 KB per ask with the exact sizes, so the agent shortens it instead of
the gateway's backstop clamp cutting it mid-block. Agents write previews only
when the person's own pack rule asks them to.

Then `make manifests generate` and copy the CRD into
`helm/poseidon/templates/crds/vessel-crd.yaml` (per CLAUDE.md).

Bound the slice (e.g. drop oldest past ~8 entries) and cap option/question
lengths in the handler so a runaway agent can't bloat etcd — same spirit as
`maxNotifyReason`.

## Gateway endpoints — only two

**`POST /agent/question`** (pod-authenticated, bearer + `X-Poseidon-Vessel`,
same middleware as the other `/agent` routes). Body: `{questions, sessionKey}`. Handler
(`gateway/internal/agentapi/question.go`, modeled on `notify.go`). Fire-and-forget
from the pod's perspective:

- Generate an `ID`, append a `VesselPendingQuestion` to `Status.PendingQuestions`
  (conflict-retried `Status().Patch`, like `recordWaitingReason`).
- Set the asking chat's activity → `waiting` (`Vessel.SetActivity`) and mirror the first question text into
  its `waitingReason` so the **existing** waiting UI still works as a fallback and channel pings are
  unaffected.
- A new question (not a re-ask) runs the modules' turn-end hooks with `Waiting`, and the idle
  report of the denied tool call that follows runs none, so a listener hears one "waits on you".
- Respond `{id}`.

The intercept hook replaces the notify + `waiting` activity
arm on the `AskUserQuestion` matcher, so this handler — not the activity hook —
owns the waiting transition. (Still deterministic: it's the agent's tool call.)
No keep-warm is needed — the pod is *meant* to sleep.

**`POST /api/sessions/{id}/answer`** (OIDC user auth, same registration as
`handlePrompt` in `sessions.go`). Body `{questionId, sessionKey, responses}`
where each response is `{selected: string[], other?: string}`. Handler:

- Validate the caller owns the chat and the `questionId` is in
  `Status.PendingQuestions`.
- **Format the answer as a prompt**, then **remove the entry** from `Status.PendingQuestions`,
  clear the waiting reason and queue the prompt in one status write (`Router.EnqueueAnswer`,
  `source: "answer"`), so a refused enqueue keeps the question and a second answer gets 409. This wakes a
  sleeping pod (it stamps `LastActivityTime`) and the operator delivers it into
  the resumed `claude --continue` session exactly like any follow-up. Example
  delivered text:
  > _You asked: "Which database?" — the user chose **Postgres**._
- Return `202`.

That's it — no `GET` poll, no `consume`, no heartbeat. The answer leg is just a
prompt with a nice template.

## In-pod interception: one `PreToolUse` hook (no MCP server)

A bash hook, `vessel/poseidon-question-hook.sh`, which `poseidon-event tool.started` runs for an
`AskUserQuestion` call (it reads `POSEIDON_GATEWAY_URL` / `POSEIDON_AUTH_TOKEN` / `POSEIDON_VESSEL_NAME`
/ `POSEIDON_SESSION_KEY`). It:

1. Reads the full `tool_input` from stdin and extracts the structured questions
   (`questions[]` with `question`/`header`/`multiSelect`/`options[]`) with `jq` —
   the notify hook already does the `.question` half; this keeps the `options`,
   `header`, and `multiSelect` the notify hook throws away.
2. `POST /agent/question` with `{questions, sessionKey}` to record it.
3. **Denies the tool** so the native TUI selector never shows and the model gets
   a clear stop instruction. Print to stdout and exit 0:
   ```json
   {"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny",
    "permissionDecisionReason":"Your question was posted to the user's dashboard. Do not call AskUserQuestion again — end your turn; you'll be resumed with the user's answer as a new message."}}
   ```
   (Exit code 2 with the reason on stderr is the hard-block fallback — it bypasses
   permission precedence — if a plain `deny` ever proves unreliable for this
   non-permission tool.)

No MCP server, no binary, no `.mcp.json` entry, no `disallowedTools`. The native
tool stays fully visible to the model.

Wire-up in the operator and `poseidon-init`:

- `operator/internal/controller/vessel_pods.go` unconditionally appends
  `POSEIDON_DASHBOARD_QUESTIONS=1` on every vessel pod.
- For Claude Code, `gateway/modules/claude/settings` checks `dashboardQuestions` (`POSEIDON_DASHBOARD_QUESTIONS=1`)
  leaves `AskUserQuestion` out of the `turn.waiting` arm of its generated `hooks.json` (a local vessel without
  the flag keeps it there, so the question waits in the pane): its `tool.started` posts the question (the gateway's `/agent/question` handler owns
  both the structured record and the waiting transition). `ExitPlanMode` keeps its `turn.waiting` arm.

## Frontend

`frontend/src/api/types.ts`: add `pendingQuestions?: PendingQuestion[]` to
`Session` and the matching `PendingQuestion`/`Question`/`Option`/`Answer` types
(mirror the CRD).

`frontend/src/lib/sessions.ts`: add
`pendingQuestion(s, sessionKey)` — the first unanswered `pendingQuestions` entry
whose `sessionKey` matches (empty key for a dedicated vessel), or `undefined`.
`needsYou` already returns true via `isWaiting`, so the board highlight is free.

`ChatConversation.tsx`: when `pendingQuestion(...)` exists, replace the
`waitReason` prose block (155-170) with a `<QuestionCard>`:

- One group per question (`header` as label); radio buttons for single-select,
  checkboxes for `multiSelect`; each option shows `label` + `description`.
- An "Other" free-text field per question.
- Submit → the `useAnswerQuestion()` hook → `POST /api/sessions/{vessel}/answer`.
  Optimistic: hide the card, show "answer sent", let the poll surface the agent
  resuming. Wake the pod first if `phase === 'Sleeping'` (as `send` does).

Harnesses that do not post to `/agent/question` produce no `pendingQuestions`, so
they keep the prose-+-terminal fallback untouched.

## Sleep/wake

Sleeping while a question is pending is a **feature, not a hazard**: the
ask-and-stop model means there's no live process to lose. A pod can idle-sleep
with an unanswered question and the PVC retains both the conversation
(`claude --continue`) and the question (it lives on the CR status, which outlives
the pod). Answering wakes the pod through the same `PendingPrompts` path that
already wakes vessels for chat follow-ups. The frontend still wakes on send
if `phase === 'Sleeping'` (as `ChatConversation.send` does) for snappier
delivery, but correctness doesn't depend on it.

### Known limitations

- **Answer is a follow-up message, not the tool's return value.** Native
  `AskUserQuestion` returns the selection inline; here the call is denied, the
  turn ends, and the answer arrives as a new user turn after wake. Inherent to
  sleep/wake — hooks can't fabricate a success result, so the only alternative is
  a blocked process. Models handle a follow-up answer fine.
- **Re-ask / deny-loop risk.** A denied call may prompt the model to re-ask
  rather than stop. Mitigated by a firm deny reason + server-side dedup; bounded
  and harmless. (An MCP replacement tool would give a marginally cleaner "stop"
  signal here, at the cost of the native name/description — the fidelity tradeoff
  we chose against.)
- **Coupling to the deny-feedback contract** — we depend on Claude Code surfacing
  the deny reason to the model and suppressing the TUI selector on deny (both
  documented today).
- The agent ending its turn after a deny is a soft contract; reinforced by the
  deny reason + a `CLAUDE.md` note.
- v1 covers `AskUserQuestion` only; `ExitPlanMode` keeps the notify/terminal path.

## Where it lives

- **Operator** — `operator/internal/controller/vessel_pods.go` sets
  `POSEIDON_DASHBOARD_QUESTIONS=1` unconditionally on every vessel;
  `status.pendingQuestions` is in `api/v1alpha1/vessel_types.go`.
- **Pod** — `poseidon-event tool.started` runs `vessel/poseidon-question-hook.sh` for an
  `AskUserQuestion` call from any harness's shim; the hook extracts the question, POSTs
  `/agent/question` and denies the tool call.
- **Gateway** — `POST /agent/question` (`gateway/internal/agentapi/question.go`) records the question and moves the chat to
  waiting; `POST /api/sessions/{id}/answer` (`gateway/internal/web/answer.go`)
  removes the entry and enqueues the formatted answer.
- **Frontend** — `QuestionCard` (`frontend/src/components/chat/`) inside
  `ChatConversation`, answered through `useAnswerQuestion`.
