# The harness contract — design

Status: **every harness is added the same way, Claude Code included.** A deployment runs an agent CLI core
does not ship, without a core change, by compiling a module and an operator adapter for it and
shipping its directory in the module's vessel image. It is the slim end of the
[harness boundary](harness-boundary.md): the capabilities in `harness.All()`, the same delivery, the
same PVC receipt. Core never names a harness in a generic mechanism: it reaches each one through its
descriptor (gateway), its adapter (operator) and its directory (pod).

## What a deployment supplies

| Piece | Where | Who reads it |
| --- | --- | --- |
| A module claiming the id | its `Manifest.Agents.Harnesses` | the gateway (`gateway/internal/agents`): an id no module claims is refused, 400 `invalid_harness` |
| The harness's descriptor | its `Manifest.Harnesses` (`moduleapi.Harness`), whose `Adapter` is the operator adapter below, named the id | the gateway: default model, provider pairing, fork/rewind caps (`Caps()`, from the `Adapter`), tool names, stores, reserved env |
| An operator adapter | a `harness.Harness` in the deployment's operator, `run.Main(run.Options{Harnesses: ...})` | the operator: readiness, delivery, confirm, interrupt, compact, kill |
| The CLI and its wrapper | the org image, under `/usr/local/bin` (not `/opt/poseidon/bin`, which the platform mount shadows), or the directory's `bin/` | the pane |
| A harness directory | `harnesses/<id>/` in the module's vessel image, or a platform build's `harnesses` context (below) | `vessel/entrypoint.sh`, `poseidon-init`, the checkpoint, the transcript snapshot and the title pass |

A module's operator adapter lives in its own package, `<module>/operator`, importing only `pkg/...` and
`api/v1alpha1`; an operator main (and the controller's tests) imports it
(`moduletree.Tree.OperatorComposers`), and so may the module's own gateway side, for its descriptor's `Adapter`. Core's operator composition (`operator/all.Options()`) installs its modules'
adapters (`gateway/modules/claude/operator`: `Harness()`, `RepairCredentialRef`; `gateway/modules/openrouter/operator`:
`OpenCode()`); a deployment's operator, which `poseidon-build` generates, appends each selected module's
`operator.New()` to it (docs/design/modules.md#building-a-deployment). Core carries no harness outside a module.

## Every vessel names its harness

`spec.harness` admits any id matching `^[a-z][a-z0-9]*(-[a-z0-9]+)*$` (`vesselspec.ParseHarness` and the
CRD pattern alike); empty is not a harness. The gateway fills a request that names none with
`POSEIDON_DEFAULT_HARNESS` (`agents.ApplyDefaultHarness`; Helm sets `claude` while `modules.claude` is
on) and refuses it, 400 `invalid_harness`, when that is unset. The operator drives only the harnesses
its `run.Options.Harnesses` installs (`harness.For`): any other id, the empty one included, gets its
pod (whose entrypoint stops with a `FATAL` line) but never its queued prompts. A harness pairs only
with the providers its descriptor lists (`agents.ResolveProvider`); the CRD checks only the ids' shape.

## The operator adapter

`pkg/harness` builds one from data, so a new TUI rarely needs new code:

- `harness.Pane(PaneSpec)` — keystrokes into the pane, as Claude Code is driven: the wrapper, the model
  default (a shell expression, `${POSEIDON_MODEL:-<default>}`), the regex matching the pane once the TUI
  takes input, the composer filter (`ComposerFilter`, or the module's own ending in `SqueezeFilter`), the
  paste chips, clear/kill keys, and optional plan-approve, interrupt, pod-env and `UserOnlyEnv` (env only
  the owner's own secrets may set; the operator masks it on every vessel with org env) hooks. `Fork` and `Rewind` make the
  harness a `harness.Forker` / `harness.Rewinder`: `Fork` stages `Delivery.ForkFrom`/`ForkAt` before a
  chat's session spawns, `Rewind` records `Delivery.RewindAt` before core restarts the pane once per
  nonce. The operator resolves a vessel's fork and rewind annotations only for a harness that has them.
- `harness.Protocol(ProtocolSpec)` — a delivery helper run in the pod as
  `<Deliver> deliver <workdir> <entry id> [final]`, for a CLI whose own daemon takes the prompt. Its `Fork`
  runs before a chat's session spawns, so the forked conversation exists before the wrapper resumes it.

A module's scripts build on the same tmux helpers core's do: `harness.BaseSession` (the entrypoint's
`agent` session ttyd attaches to), `SessionTarget`, `PaneTarget`, `ComposerScrollback`, `KeysScript` and
`ShQuote`.

`harness.Install` runs `harness.Validate` on each adapter before the manager starts: a harness that
leaves a mandatory capability unsupported or undeclared stops the operator. An undeclared optional capability
is `Unsupported`, and a capability core adds later is never mandatory, so an older adapter keeps validating.

## The harness directory

A module ships its harness in its vessel image: `module.json` names a `harnesses` directory of `<id>/` directories. Claude's is
in `gateway/modules/claude/image/`, OpenCode's in `gateway/modules/openrouter/image/`, and the platform image holds none.
Discovery looks in the platform's root first, then each mounted module's in id order (`POSEIDON_HARNESS_ROOTS`, written into
`modules.env`), and `poseidon-init doctor` fails an id found twice. Core exports no per-harness directory and puts no module's
harness commands on `PATH`: the scripts find their own files (`readlink -f "$0"`), and CLIs reach `PATH` through the module's
`path`. The mounted modules' hooks run from `poseidon-event` for every harness ([Module hooks](#module-hooks)).

A deployment that builds its own platform may still put directories into it
(`docker buildx build --build-context harnesses=<dir of <id>/ dirs> -f images/platform/Dockerfile .`):
each file in `<id>/bin/` goes onto `$P/bin` under its own name (mode 0644 for `*.js`, 0755 otherwise; a
name already there fails the build), everything else into `$P/harnesses/<id>/`. It never
replaces a module's `boot`, `render-mcp` or `harness.json`: an id found twice stops the boot. Core calls a harness only through
its directory, by path (`vessel/poseidon-harness.sh`, `cmd/poseidon-init/harnessdir.go`), at
`POSEIDON_HARNESSES_DIR`, which `$P/share/platform.env` pins to `$P/harnesses` so no org or pod env can
move it; a root that cannot be resolved means no harness is installed. A pod with an empty
`POSEIDON_HARNESS` fails its boot, and the entrypoint exports the id for everything it starts.

Every executable gets its arguments as below; `title` always gets `$1`, empty for the vessel's own session.
Exit 64 from a `boot` stage means "this stage is not mine": the entrypoint skips it, so a directory that adds a
stage later still boots on an older one. Any other non-zero exit is the failure the column names.

| File | Required | Called by | Args, stdin → stdout | Non-zero exit |
| --- | --- | --- | --- | --- |
| `harness.json` | yes | see fields below | — | the running harness's unreadable file fails the boot; another installed one is skipped with a warning |
| `boot` | yes (it names the wrapper) | the entrypoint: `pre` before `poseidon-init boot`, `post` after it, before the pane | `pre`\|`post`; exports through `$POSEIDON_HARNESS_ENV` (below). `pre` sets up the CLI's own state (on the PVC, so resume works); `post` sees the workspace, CA bundle and MCP config, and a daemon it backgrounds outlives it | 64 skipped; else `FATAL`, the agent does not start |
| `render-mcp` | no | `poseidon-init` (boot, `env`, `refresh`) | `mcpspec.Server` JSON array on stdin (possibly empty) → writes the CLI's own MCP config, removing it when empty | records `failed`, keeps the last revision and auto-approve off; boot goes on, `env` and `refresh` exit non-zero |
| `render-settings` | with `rendersContext` | `poseidon-init` (`boot` after MCP and memory, before `boot post`; `refresh` when the pinned packs change) | `boot`\|`refresh`; `pkg/agentconfig.Config` JSON on stdin (also at `$DATA_DIR/.poseidon/agent-config.json`: agent mode, dashboard questions, memory dir, OTLP endpoint, user settings, profile restrictions, skills, rules) → the CLI's own settings and, with `rendersContext`, its rules and skill layout | fails the stage |
| `title` | no | `poseidon-chat-title.sh` | `<session-key> [<attached-file>...]`, the instruction on stdin (`POSEIDON_TITLE_MODE=retitle` for a conversation digest) → the raw title on stdout; without it the chat stays untitled | no title; a later pass retries |
| `suggest` | no | a module's turn.ended hook (reply suggestions), through `poseidon_harness_dir` | `<system-prompt>`, the turn.ended event on stdin, the shim's own fields kept → the model's raw reply | no suggestions |
| `classify-turn` | no | `poseidon-event turn.ended`, when the event carries no `reason` | the turn.ended event on stdin, the shim's own fields kept → `{"reason":"completed"\|"error"\|"interrupted","detail"}` or nothing | the turn end carries no reason |
| `prepare-workdir` | no | `poseidon-ensure-session.sh`, before a chat's pane starts in a new workdir | `<workdir>` → the CLI's own first-run state and context there (core links `skills/` and copies `AGENTS.md`) | logged; the pane still starts |
| `restore` | no | `poseidon-transcripts.sh restore` on a first boot | `in-place`: after this vessel's own snapshot is unpacked, redo the first-run state `boot pre` skips on a booted disk. `fork <unpacked-archive> <session-key>`: stage that chat's conversation as the base session's fork source, print what was staged | `fork`: there was none to stage |
| `bin/*` | no | the pane, the CLI's hooks, the operator's scripts | the wrapper, hook shims, relays, helpers | — |

`poseidon-init lint-module` checks each harness directory a module image ships (`harness.LintDir`, also run by
`harnesstest.Check`): `harness.json` strict, `boot` present, `render-settings` present with `rendersContext`, and
every file named above executable.

`boot` is executed, not sourced: its own `export` reaches nothing. A step exports to the entrypoint by
appending lines to the file named by `$POSEIDON_HARNESS_ENV`, which is sourced with `set -a`:
`NAME=<value quoted with printf %q>` or `unset NAME`. Either step names the pane's wrapper as
`POSEIDON_WRAPPER`. A non-zero exit other than 64, or no wrapper after `post`, fails the boot with a `FATAL` line.

`harness.json` fields, one Go type (`pkg/harness.Manifest`); shell scripts read them through
`poseidon-init harness-field <id> <key>` (or `--all <key>` for the union of a list over every installed
directory), never with their own parser. A vessel reads the file leniently: no `apiVersion` is 1 and an unknown
key is ignored, so a directory written for a newer platform still boots; release lint refuses both.

| Field | Meaning | Read by |
| --- | --- | --- |
| `apiVersion` | `1` | lint requires it; a vessel takes a missing one as 1 |
| `processName` | the agent's process name, signalled to flush before the pod stops; omitted, none is | `poseidon-checkpoint.sh` (preStop), the running harness's only; `poseidon-event`, every installed directory's (with `inferenceEnv`) |
| `inferenceEnv` | variables that point the CLI's own inference at another endpoint or key; a shell command that sets one and runs `processName` is refused | `poseidon-event`, every installed directory's |
| `contextFiles` | repo docs the CLI reads besides `AGENTS.md` (Claude Code: `CLAUDE.md`), bare file names | the repo-doc loader in `poseidon-event`, every installed directory's |
| `repoDocsOn` | the event whose printed `{"context"}` the shim hands the model: `tool.started` (default) or `tool.finished`, for a CLI that adds context only after a tool ran | the repo-doc loader in `poseidon-event`, the running harness's only |
| `transcriptStores` | paths under `$DATA_DIR`, archived in each turn-end snapshot and restored on an empty disk. A store a one-chat fork keeps goes in the descriptor's `TranscriptStores` too | `poseidon-transcripts.sh`, every installed directory's |
| `authFiles` | paths under `$DATA_DIR`, or `$HOME` when written `~/…`, deleted when the vessel's owner changes | `poseidon-init boot`, every installed directory's and every one recorded in `$DATA_DIR/.poseidon/harness-auth-files` (a harness whose module was since switched off; only `$DATA_DIR` paths are recorded, so declare a login kept on the PVC there, not through a `~/` link) |
| `rendersContext` | `true`: the directory's `render-settings` lays out the rules and skills itself, so core writes no `AGENTS.md` or skill list | `poseidon-init`, the running harness's only |
| `events` | the canonical events the harness's shim hands `poseidon-event`; at least `turn.started` and `turn.ended` | `poseidon-init doctor` (a mounted module's hook on an event not listed is reported), `harnesstest.Check` |
| `streamsChat` | `true`: the harness posts its own chat turns (Claude Code's transcript tailer), so `poseidon-event` sends no prompt or reply text | `poseidon-event` |
| `mcpToolName` | how the CLI names an MCP tool, with `{server}` and `{tool}` once each, in either order (`mcp__{server}__{tool}`, `{server}_{tool}`, `{tool}@{server}`); omitted, a module hook cannot match MCP tools by their canonical name | `poseidon-event` (module hook matchers) |
| `noticeFiles` | paths under `$DATA_DIR`: vendor consent caches deleted unless a person accepted them in this owner's pane or the deployer pre-accepts (`POSEIDON_PREACCEPT_CLI_NOTICES`) | the entrypoint, every installed directory's |

Path lists allow globs; an absolute entry, or one that climbs out with `..`, is ignored.

## What the wrapper and hooks must do

- **The wrapper** launches the agent in the base `agent` tmux session (no args) or a chat's
  (the workdir as `$1`), resumes that workdir's conversation, reads `.poseidon-model` and
  `.poseidon-effort` in the workdir at launch, writes `.poseidon-model-active` (recording
  `${POSEIDON_MODEL:-<default>}`) and `.poseidon-effort-active` (from `POSEIDON_EFFORT`), and
  touches the exit mark (`harness.AgentExitedDir`) when the agent exits — the duties
  `gateway/modules/claude/image/libexec/poseidon-cli-claude.sh` has. A model or effort change is a respawn.
- **The side channels the wrapper honours**, all under `$DATA_DIR`: `.poseidon-initial-prompt` is the vessel's
  opening prompt, staged by the entrypoint: the base session's first launch consumes (deletes) it and starts on
  it, and while it exists the wrapper starts fresh rather than resuming. `.poseidon-cli-initialized` marks a disk
  whose CLI has booted once (the entrypoint touches it after the pane spawns, `restore in-place` on a restored
  disk): before it, there is nothing to resume. `boot pre` exports `POSEIDON_CLI_PRESEED_FAILED=1` when it could
  not lay down the CLI's first-run state, which keeps the entrypoint from touching that mark.
- **Ask** must end the turn: run the CLI with its blocking question tool off.
- **The shim** maps the CLI's own events onto the canonical ones once and hands each to `poseidon-event`
  (below). Claude Code's mapping is one `jq … | poseidon-event <event>` command per hook event in
  `gateway/modules/claude/settings/hooks.json`; OpenCode's is its plugin.

## The event stream

`poseidon-event <event>` (`poseidon-init event`, `cmd/poseidon-init/event.go`) takes one canonical event as JSON
on stdin. It reads the session's workdir from `POSEIDON_WORKDIR` (else the event's `cwd`, else `$PWD`) and its
routing key from `POSEIDON_SESSION_KEY` (else the workdir's `sessions/<key>`), runs the reactions that must stay in
the pod, and prints nothing except a `tool.started` decision and the repo-doc loader's `{"context"}`. It sends `POST /agent/events` (`harness.EventPost`)
once, which the gateway records in the chat's turn state, status line, transcript, tool log and waiting notice
(`gateway/internal/agentapi/events.go`). A turn boundary (every event but the two tool events and `session.started`, which the
gateway records nothing for) is posted before `poseidon-event` returns, so boundaries land in order, within 12 s; a tool event is posted from the detached half,
which then runs the slow reactions and the modules' hooks ([Module hooks](#module-hooks); a `turn.started`'s run
before it returns, and what they print is its stdout). It never fails the turn. A request the gateway never ran (no
connection, a 503) is retried; any other is not, as it may have landed. Beyond a failed vessel lookup, the gateway answers 503
only for a reply its chat's channel refused: the turn's state is recorded, and resending repeats only that reply. Fields beyond the canonical ones pass
through to the directory's own scripts.

| Event | Fields | In the pod | The gateway |
| --- | --- | --- | --- |
| `session.started` | `model?` | modules' `SessionStart` hooks | nothing |
| `turn.started` | `prompt` | the submit mark the delivery verifier reads | busy, "Thinking…", the person's message (none for an empty prompt or a bare `/command`) |
| `tool.started` | `name`, `input`, `id?` | a dashboard question is posted and refused, and so is a forbidden shell command (below): `{"decision":"deny","reason"}` on stdout; a shell command reaching a repo whose agent doc the session has not seen prints `{"context"}`, which the shim hands the model beside the call | the status line, labelled by the descriptor's `ToolKinds` |
| `tool.finished` | `name`, `input`, `output`, `error?`, `id?`, `durationMs?` | the PR hook and `pr-body.d` for a command; with `repoDocsOn: tool.finished`, the loader's `{"context"}` on stdout | the tool log, from a digest cut in the pod |
| `turn.waiting` | `kind` (`question`\|`plan`), `text?` | the terminal notification | waiting, "Waiting for you", the chat notification |
| `turn.resumed` | | | busy, "Thinking…" |
| `turn.ended` | `text`, `usage?`, `anchor?`, `reason?`, `detail?`, `backgroundTasks?` | `classify-turn` when no `reason`, the transcript snapshot, the respawn on changed secrets, the modules' Stop hooks, the terminal notification | the reply (its `anchor` the fork point, opaque, ≤256 bytes), idle with its reason and rate limits |
| `turn.failed` | `error`, `detail?` | the terminal notification, the transcript snapshot | idle, reason `error`, rate limits |
| `subagent.started`, `subagent.ended` | | | the subagent count |

A question to the person is the tool `AskUserQuestion` (`harness.QuestionTool`) on every harness, whatever its CLI
calls its own (OpenCode emits it too): input `{questions: [{question, header, multiSelect, options}]}`. A
`turn.started`'s stdout is the context the modules' hooks added to the prompt, plain text; a shim hands it to its
CLI as added context or drops it. The gateway answers an event name it does not know 202 and drops it, so a
newer platform's event never fails an older gateway; `poseidon-event` itself refuses an unknown name.

### What a shell command may not do, and the repo doc it reaches

`tool.started` reads a shell tool's `input.command` (or `cmd`) in `cmd/poseidon-init/policy.go`. It refuses
`git rebase --continue` chained with a push in one command, and a command that sets an installed harness's
`inferenceEnv` variable and runs its `processName`. Rules on argv live where argv is exact: `vessel/poseidon-gh.sh`
refuses `gh pr create` (PRs open through `/agent/pr/open`) and `gh pr merge` except `--disable-auto` or a repo
named `$POSEIDON_AGENT_REPO_PREFIX*` (default `agent-`, the agent's scratch repos), and the global `pre-push`
hook refuses a push to `main` or `master` outside those repos. An owner exempts further repos from the hook, not from
the wrapper, with the personal env var `PUSH_TO_MAIN_REPOS` (Settings › What sessions get): exact `host/owner/name`
entries, case-sensitive, separated by spaces or commas, no patterns. It has no `POSEIDON_` prefix because
`secrets.Reserved` refuses that to a personal value. The hook cannot tell whose repo an entry names, nor an org value
from a personal one, so only the forge's branch protection holds a shared repo's `main`. A person at the terminal is
not stopped by the wrapper. Every harness and every process gets the wrapper and the hook; only a shim that maps the decision
gets the `tool.started` refusals.

Agents work through `cd <repo> && …`, which loads no repo doc on any harness (a CLI that reads project docs once
at start, from a workspace outside every repo, never sees one). So the first shell command of a session whose cwd
or path-like words land in a git repo under `$DATA_DIR/workspace` gets `{"context"}` on the event `repoDocsOn`
names, and the shim hands it to the model (the command a string, or an argv list joined): the doc's path (`AGENTS.md`, else a `contextFiles` name) and its first screen. Each repo is announced once per
harness session (`$DATA_DIR/.poseidon/repo-docs/<session>`); a harness that loads a doc itself reports it with
`poseidon-init doc-loaded` (`{"path","session"}` on stdin; Claude Code's `InstructionsLoaded` hook), and that
repo is not announced again. The same context carries the lessons the command triggers (`packs-and-context.md`), so a
shim that drops it silences both. A CLI that adds context only elsewhere keeps it until then (Antigravity: the next
`PreInvocation`) or appends it to the command's result (Kimi, OpenCode: `repoDocsOn: tool.finished`).

## Built-ins

A harness module turns its CLI's built-in off when it publishes outside the deployment or stands in for a
Poseidon feature an agent would otherwise reach for. A command only a person can type stays. Claude Code's are
in `gateway/modules/claude/settings/settings.go`: the scheduling tools (routines), the artifacts connector
(the dump), plugin and onboarding-guide publishing, push notifications, and the `schedule`, `init`,
`update-config` (its edits are lost at the next render), `insights` and the Ship skills (`ship-local`,
`steward`, `claude-approvals`: the gateway watches PRs).

`message.delta` (token streaming) is the room left for later. `/agent/chat/stream` stays for a harness that posts
its own chat (`streamsChat`): Claude Code's transcript tailer, its pane-typed turns as `role: "user"`.

## Module hooks

A module image's `module.json` (apiVersion 2) names a hooks file, `{"hooks": {<event>: [{"matcher", "hooks":
[{"type": "command", "command", "timeout"}]}]}}`, keyed by the canonical events above (`turn.resumed` included).
`poseidon-event` runs them for every harness, in module id order, the session's workdir as cwd and
`POSEIDON_WORKDIR`, `POSEIDON_SESSION_KEY` set, after the event's pod reactions; a profiled vessel runs none. Each
command reads the event on stdin as the shim sent it (canonical fields and its own) plus `event`, `cwd` and
`sessionKey`. `matcher` is an anchored regex over the tool's name (empty or `*` takes all, events without a tool
included): an MCP tool of a mounted module's server matches as `mcp/<server>/<tool>` when the harness declares
`mcpToolName`, any other tool by the name its harness gives it. Only a `turn.started` hook's stdout is read: plain
text added to the prompt's context (above), one line-joined block per hook that exits 0, a failing or timed-out
hook's output dropped; a `tool.started` hook cannot refuse the call. `poseidon-init doctor` names a hook on
an event the running harness does not list in `events`, or on a key this platform does not know; lint refuses the
latter. An apiVersion 1 `module.json` declares no hooks: a v1 image that names a hooks file still mounts, its hooks never
run, and `doctor` warns with a line naming the module ("hooks need module.json apiVersion 2") without failing the boot.

`pkg/harness/harnesstest` is the contract suite: `Check(t, descriptor, dir)` fails where the descriptor, its
`Adapter` and `harness.json` disagree, and `Shims(t, []Shim)` runs hook commands on recorded native payloads
against a recording `poseidon-event`. The reference harness is `hack/module-fixture`'s `fixture-shell`: a fake
CLI behind a protocol adapter (`cmd/poseidon-init/fixture_harness_test.go`).

## What works, and what a harness opts into

| Surface | How |
| --- | --- |
| Delivery, confirm, retry, interrupt, compact, kill | the adapter's scripts, the receipt on the PVC. The submit marker is used when the hooks write it; otherwise an emptied composer confirms |
| Plan approval | the adapter's `Approve`; nil is a no-op |
| MCP | poseidon-init selects the servers and runs the directory's `render-mcp`, if any; core writes no MCP file (`${VAR}` references, no credentials). It records `rendered`, `unsupported` (no `render-mcp`) or `failed` in `$DATA_DIR/.poseidon/mcp-state`, and on a render the servers in `mcp-servers.json`, which `poseidon-launch-mark` hashes |
| Instructions | `AGENTS.md` (always-on rules plus the skill list) and the `skills/` farm, unless `harness.json` sets `rendersContext` |
| Tool log, activity, chat relay | the events its shim hands `poseidon-event` (`harness.json` `events`) |
| Agent traces | the operator stamps `POSEIDON_AGENT_OTLP_ENDPOINT` with `poseidon.harness=<id>`; nothing exports unless the CLI or a shim does (`poseidon-init emit-otel`) |
| Transcript snapshot and restore | the directory's `transcriptStores`; a one-chat fork carries the descriptor's `TranscriptStores` |
| Fork and rewind | refused unless the descriptor's `Adapter` has a `Fork` / `Rewind` hook (`Harness.Caps()`, `ErrNotForkable`); the session payload's `caps` carries both to the dashboard |
| Title pass, reply suggestions, turn-end reason | the directory's `title`, `suggest` and `classify-turn`; each is skipped without one |

## Rollout

Ship the operator adapter, the platform image with the directory and the org image with the CLI
before the module that claims the id: until the module is on, no spawn can name the harness. Keep the
adapter as long as a vessel of that harness exists: without it the operator holds that vessel's
queued prompts instead of driving the pane (it still idles to sleep). A pod whose platform has no
directory for its harness fails its boot.
