# Model and credentials — design

Which model backend a session runs on, and whose account pays for it. Read this
before touching `spec.provider`/`spec.model`, `gateway/internal/usercreds/`,
`gateway/internal/agents/`, `pkg/vesselspec`, or the model picker in
`frontend/src/lib/providers.ts` and `frontend/src/lib/agentCatalog.ts`.

Which of these a deployment offers is the agents registry ([modules](./modules.md),
"Agents"): core compiles two harness modules, the opt-in `claude` module
(`gateway/modules/claude`) and `openrouter` (OpenCode on OpenRouter, [opencode-harness](./opencode-harness.md)); every other harness and backend is declared by an out-of-tree module
(from an out-of-tree module repository) in `Manifest.Agents`, and documents its own backend and credential there.

Companion docs: [harness-boundary](./harness-boundary.md) for which *agent
binary* runs and how a prompt is delivered to it,
[feature-orchestration](./feature-orchestration.md) for how a decomposition
tree is built around the inheritance rule below.

## The backend: one per harness, named on every vessel

A Vessel runs the harness `spec.harness` names (the gateway's `POSEIDON_DEFAULT_HARNESS` when a spawn
names none), on the provider its module's descriptor pairs it with (`agents.ResolveProvider`): the
native provider (`moduleapi.NativeProvider`, stored as `claude` so the previous release reads it; `native`
is accepted on input, and `moduleapi.IsNativeProvider` reads both) for a harness reaching its model directly, else a
provider the module declares. The CRD checks only the ids' shape; pairing is the descriptors' job. See
[harness-boundary](./harness-boundary.md) — on a non-Claude harness, the Claude credential below is not
required. The dashboard's `ModelPicker` chooses over the catalog its modules register
(`frontend/src/lib/agentCatalog.ts`, `providers.ts`), because the gateway validates no model id beyond a
descriptor's `ValidateModel`: a drift there is a menu quietly missing a model rather than an error. A second
backend for Claude Code needs no field at all: an
`openrouter/`-prefixed model id points the harness straight at OpenRouter's Anthropic-compatible endpoint
(`providerEnv` derives the routing from the id; the entrypoint maps the mounted `OPENROUTER_API_KEY` into
`ANTHROPIC_AUTH_TOKEN` and the wrapper strips the prefix off `--model`). What varies per session is `provider`, the
`model` field (an id from the harness's backend), `effort`
(the harness's own `--effort` dial; empty leaves the model on its own default,
and a model that doesn't support the dial ignores the flag rather than
failing), and `agentMode` (`build` | `plan`). The ladder's last rung,
`ultracode`, is not a rung above `max` but the harness's own composite —
`xhigh` reasoning plus standing permission for the agent to orchestrate
multi-agent workflows itself — so a wrapper whose CLI has no such value sends only
its reasoning half (`xhigh`).
`effort` changes mid-chat exactly the way the model does, and through the
same machinery: the dashboard records `Status.Chats[chat id].Effort`,
the operator writes the session's on-PVC `.poseidon-effort` file on its next
prompt delivery and respawns only that tmux pane, so the new level takes over
from the next message and survives sleep/wake. One respawn covers both dials,
and the wrapper tests the file's **existence** rather than its contents —
an empty file is the explicit "no `--effort` flag at all", which an absent
one cannot express. A `/effort` typed inside the harness still holds only for
that session, since Poseidon never learns about it. The ladder therefore rides
every surface: `ModelPicker`'s effort strip in both composers. Its pod env var is
`POSEIDON_EFFORT`, not `CLAUDE_EFFORT`: the harness owns that second name and
exports it into every tool/hook subprocess as the *current* session's effort,
so a launcher reading it would inherit the harness's value rather than the
operator's. Claude Code reads the pack rules its `render-settings` copies into `.claude/rules/`; a harness
without one reads the `AGENTS.md` poseidon-init generates from the same always-loaded rules, so every
harness gets identical context. Credential slots: Claude (a *list* of tokens,
each an OAuth token or an Anthropic API key, one of them the default — see below); a GitHub
credential — a GitHub App user-to-server grant from Settings → Connect (required;
pasted PATs are refused with `ErrGitHubConnectOnly`) — held by the gateway to open the user's PRs
as them over `/agent/pr/open` and to link their GitHub account for
attribution, never mounted into the pod; in-pod git/`gh` run on short-lived GitHub
App installation tokens the gateway mints per vessel (see "In-pod git runs on App
installation tokens" below); and an OpenRouter key, personal or shared (see below). A harness module
adds its own slots through `h.Agents().Keys` and `Mounts` (a key for another agent provider, say).

## A model credential can be personal OR shared, and exactly one is mounted

A module declares the keys people store as `Manifest.CredentialKinds` (OpenRouter's is
`openrouterapi.CredentialKind`); a `Sharable` kind has two tiers: a personal key in the user's own
Secret, and one deployment-wide key an admin installs from Settings
(`usercreds.SharedSecretName`, gated on `moduleapi.CapManageSharedCredentials`,
which only admins hold (docs/design/authz.md)).
`usercreds.Store.AgentKeyRef` resolves them to ONE `CredentialRef` at session
create — personal wins — rather than mounting both: two `env[].valueFrom`
entries under the same name would make the winner a property of list order,
and "whose account paid for this turn" would stop being answerable from the
Vessel. This is deliberately NOT the `poseidon-credentials` Helm bundle,
which is ops-owned, `envFrom`-mounted onto every pod, and rotates only by
redeploy.

Every other vessel can receive the same key for its tools when the `openrouter`
module is enabled: its `OnCreate` hook asks for it, and
`vesselhooks.Hooks.New` mounts it when the owner or the deployment has one, skipping it when the
spawn surface already mounted `OPENROUTER_API_KEY`, so it stays one ref. It never routes the
harness — only `POSEIDON_PROVIDER=openrouter` does — and a vessel with no key still starts.
A credential switch strips the per-user Secret that key may ride on, so it runs the same hooks
again (`Hooks.Remount`) and mounts each key for the person who now pays.

## The OpenRouter model list is fetched, not written down

OpenRouter fronts
~300 tool-capable models and adds several a week, so the picker reads
`GET /api/models/openrouter` — the gateway's hour-cached, filtered copy of
OpenRouter's own index (the `openrouter` module). The filter is what
makes the list correct rather than merely long: tool-calling support is
required (an agent harness IS tool calls), and `:batch` variants and the
`openrouter/auto*` meta-router are dropped. The cache serves **stale on error** —
an empty picker reads as a broken deployment, so an OpenRouter outage keeps
serving the last good list with a `stale` flag rather than nothing.

## There is no shared Claude credential

Every vessel that needs Claude runs on its **owner's** Claude credential, and
nothing else. Vessels receive no shared Claude or GitHub token (`poseidon-gateway-github`
is gateway-only), so no path can run a chat on an account nobody chose.
Every spawn path asks the `claude` module's mounts hook (`h.Agents().Mounts`, through
`agents.Registry.MountAll`) what the vessel mounts from its owner's Secret, and the hook refuses a
vessel spending a Claude token whose owner has none (428 `missing_credentials`, wrapping
`moduleapi.ErrNoCredentials`): `vessel.Router.credRefsFor`, the dashboard's
`vesselCredentialRefsFor`, the Spawner's plan (whose resolved refs the outbox intent carries), and
and switch-credentials.
A vessel on another module's harness does not require a Claude credential to start. Reassign moves only ownership: the credential stays
until the new owner switches to their own, since a mounted token is readable by
everyone with access to the vessel. The pod is the last line: `gateway/modules/claude/image/harnesses/claude/boot`
fails the boot when neither Claude env var is set (an OpenRouter-routed vessel excepted). There is no deployment-wide fallback.

## A Claude credential is a list with one default, picked once per vessel

A person may connect several Claude accounts they own (a personal and a work subscription, say) and
switch between them; exactly one is the **default**, which every new vessel mounts. A token is never
shared across people and there is no org-wide pool: every entry belongs to the person whose Settings
holds it. The first token added is the default, the star on another moves it there, and
deleting the default makes the next entry the default. Which token a vessel runs on is decided once, in
the module's mounts hook (`gateway/modules/claude`, `mounter.mount`), in this order: the entry a person
picked for it, the entry it already pins, the entry a token drawer picks, the default. The choice
is recorded in the Vessel's `CredentialRef` (`EnvMapping` pins the chosen Secret data key → the canonical
env var), so it survives sleep/wake: the operator re-reads the spec rather than choosing again, and a live
session never changes account mid-conversation. When the pinned entry is gone, the operator re-points the
vessel at the default (`operator.RepairCredentialRef`, `claudecred.Resolve`).

The list lives in the user's Secret as a `claude-pool` manifest plus one `claude-token-<id>` key per entry,
all under the module's `claude-` prefix (`h.PersonCredentials()`). Each entry is `{id, label, mode,
default}`; a manifest without a default flag reads its first entry as the default, and a field it no longer
knows is ignored. Token writes rewrite only that manifest and its entries' keys, so another `claude-pool-`
key stays as it is; `DELETE` on the collection drops every key the module keeps. The two billing flavors
are not mutually exclusive: the mounted entry's mode decides the env var. Surface:
`/api/user/credentials/claude/tokens` in `gateway/modules/claude/pool.go`; `PATCH tokens/{id}` takes
`{"default": true}` and `{"label": …}`.

**The selector is the seam.** Any module may offer a `tokendrawapi.Drawer` (the shared service `token.draw`,
`pkg/tokendrawapi`) to choose which of the person's own tokens a fresh vessel takes: `DrawToken(ctx, ownerID, tokenIDs,
defaultID)` sees ids alone and runs only when the person chose no token and the vessel pins none, under a one-second
deadline; `ok == false`, an id not in the list, or a late answer mounts the default. The claude module looks the drawer up at
each draw, so it needs no wiring and falls back to the default while that module is off or failed. `GET
/api/user/credentials` says which picks a fresh vessel's token as `claudeSelection` (`default`, or `draw` while a drawer
is offered), and Settings words its hint from it. The drawing module keeps its data in its own store, never in the claude
module's keys.

**Per-chat switch.** A session's Logins (below) offers each module's switch. `POST
/api/sessions/{id}/credentials` takes `{module, tokenId}`: `module` "" is the module serving the session's
harness. Core rebuilds every module's mounts with `AgentMountRequest.Choice` set only on that module's hook
and `AgentMountRequest.Mounted` — the vessel's env var → data key mapping from the caller's own Secret — on
every hook, so each other module keeps its pin (`agents.Pick`). Only the caller's own logins are offered,
since a mounted token is readable from the session's terminal, and a running pod restarts because a token
is env read only at container start. A turn the harness ends on a usage limit (the `StopFailure` kinds the
module lists in `limitErrorKinds`) reports idle like a Stop; core hands the report to the module
(`h.Agents().Reports`), which posts one `claude.limit` note naming the pinned entry, so the chat says which
token ran out instead of reading "Working". The kind is kept on the chat's entry (`status.chats[id].limit`)
until its next turn starts, which marks the chat's row with a gauge
icon in place of its dot; moving onto another entry stays a person's click.

**Continuing after a usage limit.** The reports hook answers with the window that ran out
(`moduleapi.UsageLimit{ResetsAt, Window}`; Claude: weekly once `seven_day` is spent, else the 5-hour one).
Core (`agentapi/limitnote.go`) schedules `status.chats[id].limitResumeAt = ResetsAt + 2m` only for a window
of at most 24 h, a reset inside the window, an unprofiled vessel and no auto-resume within half a window
(`limitResumedAt`), and posts a `platform.limit-resume` note. The leader's `Router.RunLimitResumes` queues
`vessel.LimitResumePrompt` into each due chat in the write that clears it; any turn-starting item queued for
the chat, a new turn, a login switch, a reassign, a Failed or board-Done vessel cancels it. The dashboard's
status pill shows "Usage limit · continues 14:02".

A background subagent that dies on the limit after its chat's turn ended does the same, once however many die.
Claude Code fires `StopFailure`, not `SubagentStop`, for a failed subagent, with its `agent_id` in the payload; the
hook sends that as `subagent.ended` with the error, never as the chat's own `turn.failed`. While the chat is busy
the report only lowers the count, since its own next request hits the limit.

## A session lists every agent login its vessel mounts

One session's own card (`GET /api/sessions/{id}` and every mutation reply) carries `logins`: one row per
agent login the vessel mounts, from every module that registered `h.Sessions().Logins` — `{module,
provider, account, tokenId, mode, main, usage}` (`moduleapi.Login`). `main` marks the login the session's
own harness and model spend; core sorts main rows first, stamps `module`, and drops a module whose reader
errs or takes over two seconds. `usage` is the module's own windows (`moduleapi.UsageWindow`, a fraction
spent). Only agent logins belong here — not VCS grants or MCP connections. The dashboard's Logins
section (`frontend/src/components/chat/Logins.tsx`) draws the main login(s) and collapses secondary logins behind a
header toggle; a module's `loginSwitch` wraps its rows
in the popover that switches it, and Settings slots draw each login with the shared `LoginRow`. In core,
`claude` lists the token it mounts and `openrouter` the OpenRouter key (the owner's or the shared one,
main only when the model runs on OpenRouter). `credentialStale` beside it says the pod still runs on
credentials a switch replaced, until it restarts.

Each OAuth entry's 5-hour and weekly usage shows on its row in Settings and on its Logins row. Claude Code hands it only to
its status line (`gateway/modules/claude/image/libexec/poseidon-statusline.sh`), which leaves it in a file the Stop hook adds to its
`turn.ended` event as `rateLimits`; core passes it on unread and the module keeps the latest per
entry in `claude.claude_token_usage`, which its credentials overlay returns on `/api/user/credentials` as
`claudeUsage`. An entry no session ran on lately shows its last reading and its age, never a fresh one.

## A spawned child inherits its parent's model and effort; a root takes the launch default

`vessel.ResolveChildAgent` (`gateway/internal/vessel/tree.go`) resolves a
decomposition child's harness, backend and model to the subtask's own pin if it
has one, else the parent's **effective** model (`Vessel.ChatModel` — the parent's own chat's
`status.chats[id].model` over `Spec.Model`, since the dashboard picker
records a mid-chat switch in status only, so `Spec.Model` goes stale). An empty
result is not "no model" — the agent image floors at `claude-opus-5-5`
(`gateway/modules/claude/image/libexec/poseidon-cli-claude.sh`), which is exactly the bug inheritance fixes:
children used to carry no model and every tree silently ran on Opus regardless
of its conductor. The approving human can re-pin the whole split (`model` +
`provider` on the decomposition decision) and beats the agent's proposal —
including onto the *other* backend, since a split is fresh work and need not run
where its conductor does. The `splits` module's `applyPins`
(`gateway/modules/splits/decide.go`) is what makes that safe: a provider switch
drags a model of that backend along with it (the backend's default when the
human named none), because one backend's model id on another backend
is a session that can't start. Vessels spawned by a *human* from a tab have no
parent and keep taking the launch default — they are roots, not children.

`vessel.ChildEffort` resolves the reasoning dial the same way: the subtask's own
pin, else the parent's **effective** effort (`Vessel.EffectiveEffort`, so a
mid-chat `/effort` switch carries into children the way a model switch does).
Unlike the backend and the harness, the *agent* may propose one — how much
reasoning a subtask needs is part of how big a job it is, which is exactly what a
conductor judges when it splits work up, and the children of one split are
routinely different sizes. It rides every approval surface the model does: the
per-row picker's effort strip on the approval card, `effort` on the decision
for the whole split, and `effort` on a `/agent/spawn` subtask. An unknown level
is refused at each of them rather than dropped, because the harness only warns on
a bad `--effort` and runs anyway.

## The GitHub slot is connected, not pasted

A GitHub App's user-to-server OAuth flow fills the per-user credential slot. The
`github` module (`gateway/modules/github`) owns `/api/user/credentials/github` and
`/auth/github/callback` and serves the flow's authorize and callback legs, both behind
page auth because the callback binds its `state` to the signed-in subject. That state is an
**HMAC over the subject keyed with the App's client secret**, not a server-side session: the
gateway runs several replicas and a rollout mid-handshake must not strand a flow, and a
cookie would have needed the auth package's own secret plumbed into a second package. Core
neither serves nor reserves these paths: a core claim on either one fails the module's mount.

**This App is distinct from org-level webhooks.** Where a deployment uses the
`github` module with an org-level webhook secret
(`GITHUB_WEBHOOK_SECRET`), inbound webhooks arrive from that webhook
rather than the App. The App mints every vessel's in-pod git credential (below)
and the gateway's own installation token (`gateway/modules/github/internal/ghinstall`,
`app.GatewayToken`); moving the org webhook onto the App remains an optional
follow-up.

Two things are worth knowing about a user-to-server token. It is the
**intersection** of the App's installations and the user's own access, so a
person who authorizes while the App reaches no repository they can see gets a
real token that can open nothing — the callback checks `/user/installations`
once and reports that separately (`no-installation`, with a link to the install
page) rather than letting every future PR fail with no explanation. And
it **expires in eight hours** against a refresh token that rotates on every use,
which is why renewal lives in the `github` module's `personCreds.CredentialForUser` rather than
at the call site: the read path is the only place that knows a token is about to
be used, and it writes the rotated pair back *before* returning, so the consumed
refresh token is never re-presented. Replicas take turns at a refresh under a
Postgres advisory lock (`db.DB.WithLock`) and re-read the Secret inside it, so the
second one finds the grant already renewed instead of presenting a spent token and
telling the person to reconnect. The refresh is detached from the request, so a
closed tab cannot strand the rotated pair. `/agent/pr/open` is unchanged.

The same read path serves `vcsapi.Of(h.Services()).Person()`, which hands a feature
module a person's own account without the token. **Viewed** marks in a pull-request
module use it: GitHub keeps Viewed per account, so they
are always read and written with the signed-in viewer's own token and never fall
back to the bot's, which would mark files viewed for the deployment's bot account. Someone with
no GitHub connected, or a grant that has to be reconnected, gets a `sync` state
the dashboard shows instead, and keeps their marks in the browser.

There is no pasted PAT: the App is required, and a stored PAT reads as not connected, so Settings
shows Connect. A user-to-server token spends that person's own 5,000 requests/hour.

## In-pod git runs on App installation tokens

A vessel holds no long-lived GitHub credential. The gateway signs an App JWT with the App's
private key, mints **installation tokens** (one hour) for the vessel's owner, and hands them
over in `GET /agent/secrets`; the vessel never sees the key, a refresh token or a PAT.
The `github` module owns it (`gateway/modules/github/internal/ghinstall`, with
`internal/ghapp` speaking to GitHub) and registers it with core as the host's workload token source
(`moduleapi.VCSProvider.RegisterWorkloadTokens`); other modules reach it provider-neutrally as
`vcsapi.Of(h.Services()).Tokens()` (`pkg/vcsapi`).

**Which installations, which repos.** An owner who connected GitHub (the user-to-server grant
above) gets a token for every installation `/user/installations` returns, narrowed to the repos
*they* can reach there (`repository_ids` from `/user/installations/{id}/repositories`) — so an
agent never reaches a repo its requester can't. GitHub caps `repository_ids` at 500; above that
the token covers the whole installation and the mint logs it. An owner who never connected gets
no token, unless `POSEIDON_GITHUB_APP_ALLOW_ORG_FALLBACK` is on: then they get the installation of the
first of `POSEIDON_VCS_ALLOWED_NAMESPACES`, unrestricted. `POSEIDON_GITHUB_APP_REPO_SCOPE=installation`
gives everyone whole-installation tokens and turns that fallback on unless it is set to false. The repo lists are cached ten minutes per replica, and GitHub refuses a
whole mint (422) over one repo deleted or moved since: the gateway then lists that installation
again and mints once more. An installation it still refuses is skipped, but never the org's
quietly: a renewal keeps serving the unexpired set, and a first mint without it is due again in
two minutes, so the vessel asks again rather than holding an org-less set for the hour. Repo scope is "all" because a chat doesn't know at start which repos
it will need. Permissions are the configured set (default contents and issues write; metadata,
pull_requests, actions, checks and statuses read, so CI can be read; no workflows): a PR is still opened and merged only through
`/agent/pr/open` as the human, and branch protection holds because the App can't approve or merge.

**Lifecycle.**

| Event | What happens |
|---|---|
| boot / wake | `poseidon-init` fetches `/agent/secrets`; the gateway mints or serves its cache |
| 20 min before expiry, while the vessel runs | the `github` module's `token-renewer` (leader) mints the vessel's next set into the cache |
| 10–13 min before expiry (jittered loop in the pod) | `poseidon-init env`; served from the cache, or re-minted when a token still has < 15 min left |
| git asks for a credential | `poseidon-git-credential` reads the current file; < 5 min left → refresh first |
| git reports a rejected token (`erase`) | one refresh, at most once a minute |
| `gh` runs | the `gh` wrapper (`poseidon-gh.sh`) loads the file over a stale inherited `GH_TOKEN`, renews through the helper, and reruns once on a 401; a `GH_TOKEN` the caller set (one other than `POSEIDON_ENV_WAS_GH_TOKEN`) goes to `gh` as is, never swapped or retried |
| sleep, failure, delete, owner reassignment | the gateway revokes every token the vessel holds, renewed-away ones included (`DELETE /installation/token`) |

Tokens are cached per vessel in the module's vault (`h.Vault()`: a Secret in the gateway's
namespace that no pod mounts), minted
under a per-vessel Postgres advisory lock so replicas don't mint twice and a revoke never misses a
mint in flight. It is a session lock outside any transaction, so a mint's GitHub round trip holds a
connection but never a transaction. Revocation needs the token itself, which is why the cache is
persistent rather than per replica.

**In the pod.** The tokens land in `/run/poseidon/vcs.env` (memory emptyDir), sourced by
`BASH_ENV` beside the secrets file but left out of `poseidon-launch-mark` — otherwise every
renewal would respawn the agent's pane. It sets `GITHUB_TOKEN`/`GH_TOKEN` (the primary owner's
token, so `gh` and `curl` work unchanged) and, per host, `POSEIDON_VCS_HOST_<HOST>_TOKENS`
(namespace/token pairs) with their expiry for the credential helper (`poseidon-git-credential`),
which picks the longest namespace matching the URL (`credential.useHttpPath`).
`git@github.com:` is rewritten to HTTPS without a token, `GIT_TERMINAL_PROMPT=0` keeps git from
hanging, and with no token the helper prints one line — "GitHub isn't connected for <email>;
connect it in Settings → Connected accounts" or the mint error. The agent learns nothing new: no
skill or rule mentions any of this. Commits go out as `<slug>[bot]` with its noreply email
(override: `vcs.gitAuthor`), the human still as Co-Authored-By.

**Audit.** Every mint, renewal and revocation is a log line and a metric with the vessel, owner,
installation, account, repo scope, permissions and expiry, never the token. On GitHub the
actions show as the App, apart from the human's own PRs, so agent and human activity separate
in the audit log.

**Threat model.** A stolen token is good for at most an hour, for the owner's repos, with the
configured permissions — no merge, no approval, no workflow edit unless enabled. The App key
stays in the gateway. **Kill switch:** suspending the installation or deleting the App's private
key invalidates every outstanding token at once; the gateway then mints nothing and vessels print
the error line until it is restored.

**Not covered.** GitHub Packages refuses App tokens, so package-registry restores
that require `read:packages` need a PAT the deployment provides itself; the platform
supplies none. The gateway's own reads use App installation tokens (`ghinstall`'s
`GatewayToken`); a `GITHUB_TOKEN` in the module's env is only a fallback PAT for an
owner the App is not installed on, or for a deployment with no App.

**Configuration.** Configured on the `github` module (`modules.github.env` / `envFrom`) with its App id, private key, `permissions`, and `repoScope`; a deployment that wants
the App to reply to reviews, rerun CI or push changes to `.github/workflows` adds `pull_requests`, `actions` and
`workflows` write, at the cost of the agent being able to call the merge API; the App must be installed on every
account whose repos vessels push to (public App, "All repositories"). The App is required: with
none configured, vessels have no git credential and say so.

**Follow-ups.** Moving org webhooks onto the App. User-to-server tokens never go into pods.
