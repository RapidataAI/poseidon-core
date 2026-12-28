# Feature modules

Poseidon is a **modular monolith**: a core (vessel lifecycle, chat, identity and
auth, credentials, packs, inbox, PR tracking) plus **feature modules** (the core
modules compiled into `poseidon-core`, plus any out-of-tree modules a deployment
compiles in) in the one gateway binary. A module owns a directory, a Postgres
schema, its routes, its UI and a CODEOWNERS line, and runs on a deployment only
when its Helm values switch it on, without touching core.

The shape is not invented here:

| Concern | Precedent we copy |
|---|---|
| Contract (module-scoped services, core-owned extension points, schema per module) | Backstage new backend system |
| Mechanics (explicit compiled-in registry, compiled-in ≠ enabled) | Caddy modules, CoreDNS `plugin.cfg` |
| Boundaries (compiler + one test + a shrinking ratchet file) | Spring Modulith verification, Shopify packwerk `package_todo.yml` |
| UI (one Vite build, data-first manifest) | VS Code `contributes`, Backstage new frontend system |
| Toggle (Helm values read at boot, never a runtime installer) | Red Hat Developer Hub `dynamic.plugins[].disabled`, Argo CD extensions |

Rejected: Go's `plugin` package (toolchain lockstep, "relatively unused/unsupported"),
HashiCorp go-plugin for in-tree code (every core call becomes RPC), Module
Federation (singleton bugs; we own the one build), uber/fx and google/wire (runtime
reflection; archived), `init()` self-registration.

## Layout

```
pkg/moduleapi/                  the contract a module compiles against (public: importable from other repos)
pkg/moduleapi/moduletest/       a fake Host for module tests, plus the migrated test database
gateway/internal/modhost/       core's Host: enabled set, migrations, provisioning, mounting, /api/modules
gateway/testdb/                 boot-shaped test database for moduletest (public, so outside internal/)
gateway/modules/all/            the compiled-in list (`core.go` in poseidon-core; one line per module)
gateway/modules/<id>/           a module: module.go (New), handlers, store, tests
  migrations/                   its golang-migrate stream, applied to schema <id>
  queries/  sqlc/               its own sqlc block (sqlc.yaml); schema = only its migrations
  sqlc_schema.sql               declares the schema to sqlc (the host creates it)
gateway/modules/boundaries.todo known boundary violations; may only shrink
frontend/src/modules/<id>/      its UI: index.tsx exports defineModule({...}); api.ts, types.ts
frontend/vite.config.ts          poseidonModules([...]): the compiled-in UI list — one line per module
helm/poseidon/values.yaml       modules.<id>.enabled, .env, .envFrom
.github/CODEOWNERS              /gateway/modules/<id>/ and /frontend/src/modules/<id>/ → its owners
```

A module outside core lives in any git repository with the same layout: `modules/<id>/` (Go, `web/` UI,
`image/`, `operator/`) and `packs/modules/<id>/`. A deployment compiles it in by naming it in `poseidon.yaml`;
`poseidon-build` writes the gateway, operator, dashboard and images (Building a deployment, below).

## The modules

Core compiles the modules in `gateway/modules/all/core.go` (those with dashboard UI are in
`MODULES` in `frontend/vite.config.ts`). Additional feature modules (chat
platforms, schedules, other agent harnesses, etc.) live out of tree (in an out-of-tree module repository or a
deployment repo) against the same `pkg/moduleapi` contract. A module runs only
when Helm sets `modules.<id>.enabled: true` (or `modules.preset: core` for
`dump` and `transcripts`). The schema is
where its tables live; "—" means it owns none.

| Module | Owners | Schema | Routes, services and verbs | Dashboard | Workers |
|---|---|---|---|---|---|
| `browser` | @LucStr | — | no routes; vessel image with Chromium, Playwright MCP and a public `recording` exposure (port 8930) | — | — |
| `claude` | @LucStr | `claude` | dashboard `/api/user/credentials/claude`; agents: harness `claude`, model prefix `claude-` | Settings → Claude credentials slot, harness & model picker, login switch | — |
| `dump` | @LucStr | — | agent `/agent/dump`; public `/dump`; host `POSEIDON_DUMP_PUBLIC_URL`; `/dump/_share` on `POSEIDON_DUMP_PUBLIC_LINK_URL`; offers `dump.publish` | chat-note icon | — |
| `github` | @LucStr | `github` | dashboard `/api/user/credentials/github`; page `/auth/github/callback`; webhook `/webhook/github`; VCS provider, offers `vcsapi` | Settings → GitHub connect slot | `external-pr-sweeper`, `token-renewer` |
| `mcp` | @LucStr | `mcp` | dashboard `/api/connections`, `/api/mcp-changes`, `/api/mcp-delegations`; agent `/agent/mcp`; page `/auth/mcp/callback`; uses `dump` (`dump.publish`); Inbox order 30 | Settings → MCP servers & Proposals from teammates, Inbox section, change-set chat cards, `/inbox/mcp-changes/:changeId` | `change-set-sweeper` |
| `memory` | @LucStr | `memory` | dashboard `/api/memory`; agent `/agent/memory`, `/agent/memory/dream`; profile `memory-dream` | Settings › You → Memory panel | `dream` |
| `openrouter` | @LucStr | — | dashboard `/api/models/openrouter`; agents: harness `opencode`, model prefix `openrouter/`; the OpenRouter key on vessels | Settings → OpenRouter key slot, model picker | — |
| `splits` | @LucStr | `splits` | agent `/agent/spawn`, `/agent/message`; session verb `decomposition`; offers `splits.tree`; Inbox order 10 | approval card in the proposing chat (`proposal` overlay), Inbox section (approvals), chat notes | — |
| `threads` | @LucStr | `threads` | no routes; offers `threads.store` | none of its own (the module that opens a thread draws it) | — |
| `transcripts` | @LucStr | — | dashboard `/api/transcripts`; agent `/agent/transcripts` | Restore chat card/drawer section & gone-chat restore action | — |
| `write-runs` | @LucStr | `write_runs` | dashboard `/api/runs`; agent `/agent/run`; sidecar `/runner`; offers `write-runs.registry` and `write-runs.runs`; Inbox order 20 | Inbox group tab (Write runs), Inbox section, approval chat cards | `sweeper`, `run-pods` |

Comment threads live in the `threads` module, which offers a `threadsapi.Store` under
`threads.store`. A module built on it requires `threads` and files each thread under its own
subject, keeping where it sits as the thread's anchor JSON.
`pkg/threadsapi/threadstest` is a store to offer with `moduletest.WithService`.

Core keeps chat, sessions and their verbs, the Inbox's own buckets, PR tracking,
identity, credentials, packs and vessels. Module SQL reads tracked vessels
through `public.work_v` and starts or tracks work through `h.Work()`.

## The Go contract (`pkg/moduleapi`)

```go
type Module interface {
	Manifest() Manifest
	// Build stores, register routes and contributions. No goroutines: use h.Worker.
	Provision(ctx context.Context, h Host) error
}

type Manifest struct {
	ID           string           // permanent: schema, route stubs, UI id, Helm key; ≤ 63 (≤ 40 with Vessel); never public, core, preset or exposures
	Title        string
	Owners       []string         // GitHub handles; must match CODEOWNERS
	Requires     []string         // module ids that must also be enabled (boot order + fail together)
	Uses         []string         // optional module ids (boot order only; stays on when absent)
	Migrations   fs.FS            // nil when the module owns no tables
	Paths        Paths            // every route prefix it registers, per surface
	HostEnv      []string         // env vars naming a URL whose host it serves whole (Hosts().Host); stubbed while off
	NamespaceEnv []string         // optional env vars naming extra namespaces for Cluster().PodLogs
	Profiles     []Profile        // restricted vessel profiles this module may spawn
	Agents       AgentIDs         // providers, harnesses and model prefixes it brings ("Agents" below)
	Permissions  []PermissionRule // module-owned permissions (<id>.<name>), beside the implicit <id>.view
	Access       Access           // <id>.view's default role; routes another permission guards
	Capabilities []CapabilityRule // deprecated: Permissions
	Settings     []Setting        // the env vars it reads, each with its kind and default ("Settings" below)
	Vessel       *VesselPart      // its vessel image and the ports its servers there listen on; nil: none
}
```

A module with `Vessel` set ships a vessel image beside its Go package, built `FROM scratch` with a
`module.json` at its root (binaries, env, MCP servers, hooks, packs). Every vessel spawned while the module
runs mounts it at `/opt/poseidon-modules/<id>`; a vessel spawned while it is off never sees it
(docs/design/vessel-runtime.md, docs/adr/0005).

`Host` hands a module its scoped services: a logger tagged `module=<id>`, the pgx
pool (never nil on a running gateway), env, the gateway's metrics, one `Router` per surface,
`Worker(name, run)`, `Enabled(id)` and core's services (below). Each surface router applies that surface's
auth and puts a `moduleapi.Viewer` into the request context, so a module never parses
a cookie or a vessel token. `UserID`, `Email` and `Name` are the signed-in person
(dashboard and page surfaces; key per-person rows by `UserID`, never by email); on the agent surface they are empty and
`Vessel`, `VesselOwnerID`, `VesselOwnerEmail`, `VesselOwnerName` name the caller and whom to credit:

| Surface | Auth | Viewer |
|---|---|---|
| `Dashboard()` | session cookie (`apiAuth`) | the signed-in person |
| `Agent()` | vessel token (`agentapi.Authenticator`) | the calling vessel and its owner |
| `Webhook()` | none — the module verifies its own signature | none |
| `Sidecar(auth)` | the module's own `SidecarAuth`, nothing of core's | `Surface: sidecar` and the `Vessel` auth named |
| `Page()` | session cookie, else a redirect to sign in (`pageAuth`) | the signed-in person, `Surface: page` |
| `Public()` | none — anyone may call it; the module gates each request (`h.Identity()`) | none |

An agent route must say whether a successful write posts a note into the calling
chat: `h.Agent().Handle(pattern, handler, moduleapi.Noted(describe))`,
`moduleapi.Quiet(reason)` or `moduleapi.InHandler()` (the handler then calls
`h.Agent().PostNote(r, sessionKey, note, action)` with the `sessionKey` its body or
query named, or `""` for the `X-Poseidon-Session` header's chat, as core's in-handler
routes do). The zero `Note` and a reasonless `Quiet` are registration mistakes (below);
it is the module-side half of `agentapi.NotedRoutes`, and a `Noted` route gets the
same capture and ten-minute repeat suppression (`agentapi.ActionNotes.WrapDescriber`).

Every pattern a module registers must sit under one of its declared `Paths`.
Prefixes live under their surface's root — dashboard `/api/`, agent
`/agent/`, webhook `/webhook/`, page `/auth/`; sidecar and public ones sit at `/`,
outside every other root — and must not overlap another
module's (a boot error). A page route (a browser navigation such as an OAuth connect leg or
callback) sits under a `Paths.Page` prefix or one of the module's dashboard prefixes, where
it takes the requests it matches and the dashboard's auth keeps the rest. Modules mount after core's routes, and the host checks each
prefix against every pattern core registered (`gateway/server`'s `routeMux` records
them): a prefix that is, covers or sits inside a core route — `/`, the surface
roots' fallbacks and the subtrees core opens aside (`/api/sessions/`, whose other first
segments are vessel names: a module's `/api/sessions/drafts`; `/api/chats/`, whose
other first segments are chat route ids) — fails that module and leaves
the path to core, so a leftover core route never panics the gateway mux at boot.
`gateway/server`'s tests and `gateway/integrationtest`'s (core module integration tests mounting
`all.Core()` through `gateway/server/servertest`) mount them next to the routes `Run` spells out, so CI fails first.

The host serves a module's surface from one inner mux, reached from the gateway mux
through each prefix, its subtree and every method-less route pattern, so an unmatched
path there gets the module's 404 or 405, not the SPA. Route telemetry (`http.route`,
the span name) is labeled by that gateway pattern: the same labels core registered
before a move, never `METHOD /path`. Existing modules keep their URLs (vessels'
skills call them) — changing a URL and a boundary in one step is the
Backstage 1.24 mistake.

**Interfaces a module implements stay frozen.** `Module`, `Channel`, `InboxSource`, `PROpener`,
`WorkloadTokenSource`, `harness.Harness` and `vcsapi.Provider` never gain a method: new behaviour comes as an
optional interface core detects by type assertion (`harness.PodEnver`). An interface shipped with an embeddable
base (`vcsapi.Unimplemented*`, `writerunsapi.BaseProvider`) may grow, and only together with its base.
Interfaces core implements for modules (`Host` and its points) grow freely.

### Settings

A module declares every environment variable it reads in `Manifest.Settings`: `Setting{Env, Kind, Default, Secret, Min, Max}`.
Kinds are `string`, `bool`, `int`, `duration`, `url`, `list` (comma-separated) and `json`; `Env` may end in `*` for
names computed at runtime, `Min` and `Max` bound an int or duration (`Max` also a list's length), and a `Secret` is always a string, since no render can
check its value. Variables in `HostEnv` and `NamespaceEnv` count as declared, and so do core's own that a module or a
`pkg/...` helper reads (`coreEnv` in `pkg/moduleapi/settings.go`: blob storage, run pods, `GATEWAY_PUBLIC_URL`,
`POSEIDON_VCS_*`…), which no manifest may declare. Settings cover the gateway; a controller's variables stay its own.

- **One parser, one default.** A module reads `h.Settings().Duration("POSEIDON_X_INTERVAL")` (`String`, `Bool`, `Int`,
  `List`, `JSON`) and never parses or defaults a value itself; `h.Getenv` is the same value unparsed, for a helper that takes a
  getenv. A setting without a `Default` reports its absence through `Has`. Empty counts as unset.
- **A malformed value fails its module**, and those that require it, before `Provision`, naming the variable.
  Two modules may declare one variable only identically, `Helm` and `SecretRef` aside, which one of them may leave out (a boot error).
- **`Helm` names its key.** `Setting.Helm` is the setting's path under `modules.<id>`, and core's chart renders it: no
  template, ConfigMap or hook repeats it. Set means anything but null, `""` and `[]`, so `false` and `0` render; a list
  takes an array or a comma-separated string, a `json` setting a map or array, and a value of another type fails the
  render naming the key. Core's chart sees only the deployment's values, never a sibling chart's `values.yaml`, so a
  default lives in `Default` alone. `SecretRef{Name, Key | KeyPath, Optional}` reads it from the Secret that the values
  name at `Name`; a `Secret` setting takes only that. A value the chart computes, or one whose `""` means something, stays in
  `hooks.yaml`.
- **`helm/module-settings.yaml`** lists what the chart renders: id, variable, path, kind, bounds, Secret. `moduletree.Check`
  writes it from the manifests (`Tree.ModuleSettings`, `go test -update-module-settings`) and fails when it is stale;
  core's own is `helm/poseidon/files/module-settings.yaml`. `hack/gen-module-schema -settings <file>` prints each module's
  schema properties from it, which the module's chart lays its own keys over and closes.
- **`Editable` with a `Label` and `Help`** lets people change a setting in Settings › Modules. A value counts in
  this order: the Helm env when set and not empty, the saved row (`module_settings`, the text the variable would hold), the
  default. It says the module reads the setting live: `h.Settings()` is a snapshot, so take one per request or poll, never
  in `Provision` (tests fail on that). Refused on a secret, a `*` name, `HostEnv` and `NamespaceEnv`. A saved row that no
  longer parses is ignored with an error logged and shown as invalid on the page; only a Helm value fails a module. In a test, `host.SaveSetting` changes one live.
- **An undeclared read** fails the test on `moduletest` and `servertest`. The running gateway logs it once as an error
  and still returns the value: a module may take an empty allowlist as "anything", so hiding it could lift a limit.

**Saved rows** (`gateway/internal/modsettings`) are read before modules provision and every 30 seconds after, on every replica,
since each serves requests; a save refreshes the replica that took it. A failed refresh keeps the last good rows; if the first
read fails, editable settings run on Helm and defaults until one succeeds. `GET /api/settings/modules` lists the editable settings
of the enabled modules, `PUT /api/settings/modules/{id}` saves `{key: text or null}` whole or not at all, both for holders of
`core.manage-module-settings` (scoped by module, admin by default). Settings lists each of those modules under **Modules**, on
a page of its own at `/settings/modules/<id>`: a level below the section slugs, so it never meets a section a module contributes. The page
states `Min` and `Max` itself, so `Help` leaves them out. A save under a key Helm sets is kept and takes effect
once Helm stops setting it, so a value moves out of Helm without a gap: save it, then drop the Helm key. A chart must then render the key
only when the deployment sets it, or its default would count as Helm's.

**Settings or a table of your own?** A plain value with a declared default is a setting. A module keeps its own table only
for state, or for checks core cannot express (a value that must exist elsewhere, one per person).

**Rolling back** to a gateway from before saved rows ignores them: it runs on Helm and defaults until it is rolled forward, and
the rows are kept. A custom role naming `core.manage-module-settings` is unknown to it; remove such grants first (authz.md).

### Everyday host and seams

`moduleapi.Host` is two interfaces. `HostEveryday` is what most modules live on. `HostSeams` holds the parts that reach into
something core keeps for itself: `Channels`, `Inbound`, `Conversations`, `Memory`, `PackMCP`, `Runners`, `Secrets`, `Person`,
`Work`, `Credentials` and `VCSProvider`. A module lists the ones it uses in `Manifest.Seams`, so a review sees them in one
line. A use it did not list fails the test on `moduletest` and `servertest`; the running gateway logs it once and it still works.

### Core services for modules

`main` builds these before `Provision` (boot order step 3) and `modhost` hands them out:

- **`h.Spawner()` starts a vessel.** `Prepare` refuses an invalid provider, harness, effort
  or agent mode (400), resolves the owner's Claude credential and an OpenRouter key when the
  harness or model needs one, and names the vessel. `Spawn` then writes, in one transaction:
  the owner (`OwnerName` renames an existing person, so pass `Users.Lookup`'s name to keep
  it), the chat (`SpawnRequest.Chat`, in a savepoint: a failed chat leaves `ChatID` empty,
  or with `Required` fails the spawn), the vessel as building tracked work on a fresh card
  (`Tracked`, whose id comes back as `Spawned.CardID`), the
  spawn request on the vessel's row (`vessels.spawn_spec`), and last the module's `within(ctx, tx, spawned)`, whose error rolls
  all of it back. A caller that owns its transaction calls `plan.Enqueue(ctx, tx)`. A
  refusal is a `*moduleapi.SpawnError`; `moduleapi.WriteSpawnError` answers it exactly as
  core does (428 `missing_credentials` or `needs_openrouter_key`) and returns false for any
  other error, which is the caller's to answer. **A module never writes `vessel_intents` or
  mints a vessel name itself**, and checks `Authz` first: the spawner does not.
- **A vessel that reads untrusted input gets a profile.** `Manifest.Profiles` declares one
  (`moduleapi.Profile`: a name starting with the module id, the `/agent` routes it may call,
  whether it has the web, and `Pack`, the org pack holding `profiles/<name>/`) and
  `SpawnRequest.Profile` asks for it. The pack owns the content, changed by a publish, not a PR:
  `profile.yaml` (`skills`, `mcp`, `secrets`, `model`, `effort`, `deny`; `packs.ProfileSpec`) and
  `AGENTS.md`, its rules. The pack asks, the module caps: `mcp` and `secrets` are cut to the manifest's
  `Allow`, and `agentapi` admits `GET /agent/secrets` (only those names) and `/agent/mcp/<id>` (only
  those ids). Untrusted input, private data and sending out never meet: a `Web` profile allows none
  unless its module's review says why.
  The spawn reads it at the pack's newest revision and pins the effective profile in
  `spec.snapshot.profile` (`gwpacks.Resolver.Profile`); a publish that would leave a profile naming a
  missing skill is refused. A profile without `Pack` keeps its Go `Skills`. `Profile.Seed` (embedded
  `profile.yaml` + `AGENTS.md`) is the default: at start the gateway publishes it, as the system, into a
  pack that has no `profiles/<name>/` yet (`Store.SeedProfiles`); from then on only a person changes it —
  an agent's publish touching `profiles/` becomes a proposal a person approves (`ErrAgentProposes`).
  Editing the embedded seed changes nothing in a pack that already has the profile: publish the edit there too. People edit one in
  the profile row in Settings › What sessions get (`GET/PUT /api/agent-profiles`, `web/agentprofiles.go`): skills, model,
  effort, blocked tools, brief, and the grants inside `Allow`; web and `Allow` show locked.
  Such a vessel mounts only the owner's Claude credential: no shared bundle, org or personal
  secrets beyond its profile's, Kubernetes token, memory, other MCP servers, runner, Docker or repos, and only the org pack
  of its snapshot plus the packs the profile pins, cut to the profile's skills, the platform's
  rules and the profile's `AGENTS.md`. `agentapi` admits it to
  its own lifecycle routes and the profile's, 403 for anything else; a module reads
  `Viewer.Profile` and `Viewer.Web`, and serves a `Web` vessel restricted content only as
  metadata, so untrusted input, private content and the network never meet in one session.
  Without `Web`, the network is cut below the harness too: the spawn pins `spec.snapshot.profile`,
  the operator labels the pod (`vesselspec.LabelProfile`/`LabelWeb`), and the chart's
  `poseidon-profile-egress` NetworkPolicy lets it reach only the gateway, DNS, the agent-trace collector
  (`sessions.profileEgress.otlpCollector`) and `sessions.profileEgress.cidrs` (the Claude API) — `curl` included. A profiled vessel is never re-pinned.
- **A child of a live vessel** is `SpawnRequest.From{Vessel}`: the parent's owner, profile confinement
  and pack snapshot, and every agent field the request leaves empty resolved as a split's child
  (`vessel.ResolveChildAgent`; a pair no pod boots is `400 bad_subtask`), keys mounted as
  `ViaDecomposition`. Every spawned vessel mints a uniform `ves-…` name; `SpawnChat.ParentVessel` nests its chat under that vessel's dashboard chat when it has one.
- **What the Spawner cannot do yet.** It starts a fresh `ves-…` vessel on a fresh card. A
  module's own card starts through `Work().Start` instead (with the card's id and prompt images).
- **`h.Conversations()` starts and binds vessels that only host a conversation** (a document's
  authoring session, say). `Start` creates the interactive `session-` vessel at once, with no
  prompt, chat or tracked work (its first prompt goes through `Chats().Inject`); `Open` returns
  the dashboard chat keyed on a `ChatRef`'s session key, else the vessel's name, opening it for
  the owner; `Detach` untracks a vessel that was tracked work. Register
  `Work().MarkConversations` too, so core never tracks it again.
- **`h.Authz()` is core's role policy** (docs/design/authz.md). `Can(ctx, userID, p)` fails
  closed on a role lookup error and gives a person no role binding names nothing. A module's own actions go in `Manifest.Permissions` (`<id>.<name>`,
  a title, a default role, `Scoped` when checked with `CanOn` on a resource), which `Can` decides
  while the module is on; `/api/access/catalog` lists them. Check a named permission, never a role:
  an admin-only action is a permission whose default role is admin. The host checks `<id>.view`, or
  the permission `Access.Routes` names for a pattern, before every dashboard, page and agent route,
  and before the module's session and chat actions and overlays.
- **`h.Users()` are core's people**, the target of a module's foreign keys to `users`:
  `Lookup`, `Ensure`, which never renames an existing person, and `ByID`, which resolves
  such a foreign key (a module's queries never join `users`). Key per-person rows by
  `moduleapi.NormalizeEmail`.
- **Posting as the chat bot is the chat platform's** (`chatapi.Messenger`, `pkg/chatapi`): one
  module offers the shared `chat.messenger` and any module takes `chatapi.Of(h.Services())`
  (`DirectMessage`, `PostToSpace` into a space on the platform's post allowlist), which delivers
  nothing while none is on. docs/design/chat-channel.md

`moduletest` fakes the three, and the Messenger service: `Authz` allows everything (`WithAuthz`), people live in
memory or, under `WithDB`, in the test database's `users` (`WithUsers`), a `Spawner`
records each spawn and refusal (`host.Spawns()`; a prepared plan once it is enqueued) and
runs `within` in a real transaction under `WithDB` (`WithSpawner`), and a `Messenger`
records what was sent (`host.Messages()`, `WithMessenger`), offered as `chat.messenger`. `Conversations` names the
vessels it would start, keeps chats in memory or, under `WithDB`, in the test database's
`chats`, and detaches the vessels its `Tracked` lists (`WithConversations`). The `CardID`
and `ChatID` the Spawner fake hands back name no row, so a module table with a foreign key to
`chats` needs core's spawner in its test. Like the gateway, `moduletest.New` seals
the host after `Provision`: a later route or worker panics.

### Core extension points

A module whose configuration can be wrong in a way only the binary notices implements `moduleapi.Preflighter`:
the gateway calls `Preflight`, with the module's own `Getenv`, for each enabled module before `/health` binds, so a bad rollout stalls instead of
failing the module (`write-runs` checks its run-pod settings there).

Beyond those four services, core owns a set of points a module plugs into; each is a
typed seam in `pkg/moduleapi` that `modhost` implements from `main`'s singletons, taking a
`pgx.Tx` where it shares core's transaction, never core's sqlc types. They share these rules:

- **Registration happens in `Provision` only**: a later call panics, as `Worker` does.
  What a module registers counts only if its `Provision` returns nil; a registration that
  collides with core or another module (a session overlay key, a verb, an Inbox key, kind
  or order, a chat kind or relay name, a host) fails the module whole. A module that is
  disabled, or failed at migration, provision or mount, contributes nothing: its hooks,
  overlays, lister, Inbox buckets, chat kinds and relays, VCS subscriptions, vessel hooks
  and host routes stop running, and its declared session verbs answer like its prefixes.
- **A module's contribution never breaks core's request**: a hook runs in a savepoint, an
  overlay, lister or Inbox source that errors, panics or times out loses only its own
  keys, bucket or say, and every call is timed in
  `poseidon.module.hook.duration{module,point,outcome}`.
- **Core's own chat kinds register as `core`** (`moduleapi.CoreChatKinds`); every other
  contribution is a module's, made in its `Provision`.
- **Anything else a feature needs from core** is a new typed seam here, added before that
  feature moves; until then it stays in core. Data a core table holds for a feature moves
  into the module's schema in one migration, never behind a core → module foreign key.

`Requires` orders boot and switches a module off with its requirement; `Uses` orders boot the
same way but leaves the module on without it. Modules never import each other. The one way a
module reaches another is `h.Services()`: it `Offer`s a value named `<own id>.<name>` whose type
lives in `pkg/...`, and only a module that `Requires` or `Uses` it may `Use` that name (anything
else panics, failing the module); under `Uses`, `ok` is false while the other is off, which is
how a module hides an action that leads into another module while that one is off. An offer counts once Provision returns nil;
a `moduleapi.ServiceKey[T]` pairs a name with its type, and the `pkg/...` package's typed `Offer`/`Use` built on it
(`vcsapi.Offer`, `dumpapi.Use`…) are the way in; an offer under a core key's name that is not a non-nil `T` fails its module's Provision.
moduletest's `WithService` and `Offered` stand in for both sides. `h.Enabled(id)` only hides a
module's own feature that leads into module `id`; never use it to call into another module.

#### Tracked work and sessions

Core keeps the work record (the `vessels` row: work-state, PRs and the
card it is the work of) and `GET /api/sessions`; a module reaches both through two points,
`h.Work()` and `h.Sessions()` (`pkg/moduleapi/work.go`, `sessions.go`; core's registries
are `gateway/internal/extpoints`). Core has no Feature: cards, todos and notes are a
module's own rows, and module SQL reads a vessel's work through `public.work_v`.

- **Work hooks.** `Work().OnTracked(hook)` runs whenever a vessel becomes tracked work (a
  mirror, a spawn or a card's start; `WorkEvent.Origin`) inside core's transaction, in a
  savepoint with a 2 s `statement_timeout`: an error or panic rolls back only the hook, is
  logged and counted, and never fails the core write. The event carries the card id, title,
  brief and owner, so the board files the card with no read back into core.
  `MarkConversations(check)` tells core a vessel only hosts a conversation (a document's
  authoring session): it gets a chat-backed `vessels` row and is never tracked.
- **Work-state.** `Work().SetState(vessel, state, derived)` moves a tracked vessel's column;
  `OnStateChanged(hook)` runs after every committed move (`WorkChange{From, To, Derived}`;
  `Derived` is a roll-up's or a person's move, which wakes no session). `ShowLineage(fn)` makes
  core read a live session's `parentRef`/`featureRef` from the module instead of the CR.
- **Work writes.** `Track` (board work makes a live vessel tracked work), `Start` (spawns the
  viewer a vessel on a module's card, under the card's id, and fires the start hooks) and
  the card image routes. A refusal is a `*moduleapi.HTTPError`, written by
  `moduleapi.WriteHTTPError` with core's exact bytes (it answers a `*SpawnError` too).
- **The session list.** One module may `SetLister`: core lists the Vessel CRs once, the
  lister picks `[]CardRef` (a live vessel, or a `RecordCard` with its own overlay keys in
  `Extra`), and core renders, filters by `?phase=` and sorts. Without a lister,
  or when it declines, core serves its own unpaged feed: live tracked vessels and every
  other one that is not a conversation.
- **Overlays.** `Overlay(SessionOverlay{Keys, Read})` adds permanent wire keys to every
  session object core serves (lists, `GET /api/sessions/{id}`, every mutation reply);
  `Read` gets the rows index-aligned and the viewer, and a nil value removes a key.
  `Pending: true` marks keys listing what a session waits on a human for: core reads such
  an overlay only for `GET /api/sessions`, one session's card and the mutation replies
  (and `Cards` with `CardOptions.Pending`), not for sprint or epic lists or a chat verb's
  reply. The `write-runs` module's `pendingRuns`, and the `mcp` module's `pendingMcpChanges`
  are Pending overlays; core registers none. A
  Pending overlay with `Asks` words its value as the ask a chat's state shows (it ranks above
  a running turn); one without reads as a held write, which ranks there too.
- **Summaries.** `GET /api/sessions?view=summary` lists the same cards as compact rows (no
  prompt, questions, proposal or scripts) for the board and other lists; a card's bodies come
  from `GET /api/sessions/{id}` when it is opened. An overlay joins through `ReadSummary`, which
  returns a `SessionSummaryPatch` per row: `NeedsYou` (core ORs them into `needsYou`) and
  display `Fields` from its own `Keys`. A Pending overlay must have one (boot fails without);
  `NeedsYouWhere(waiting)` covers the common shape.
- **Session actions and annotations.** `POST /api/sessions/{id}/<verb>` for a verb in
  `Paths.SessionActions` dispatches to `Action(verb, h)` behind the session's access gate, or past it with
  `moduleapi.Ungated()`, when the handler decides who may act and `moduleapi.CanWriteVessel(ctx)` says
  whether the caller may change the session; core's own verbs win, and a
  disabled or failed module's verbs answer `404 module_disabled` / `503
  module_unavailable` like its prefixes. `OwnAnnotation(key)` claims a Vessel annotation;
  `Live` and overlay rows show a module only its keys, and `SetAnnotation` writes only them.
- **Ending a session.** `Delete(v, vessel)` is the dashboard's delete for its owner or an admin
  (`ErrNotSessionOwner` otherwise): work untracked, chats archived, Vessel CR deleted; a gone vessel is nil.
- **Restart reasons.** `RestartReasons(fn)` adds to what a running session's restart would
  apply: `fn` gets the vessel and its pod's start, and each `RestartReason{Change, Server}`
  joins the pack updates on the session card. The `mcp` module reports a server connected
  after the pod started (`mcp-connected`).
- **Rendering for a module.** `Cards(refs, CardOptions)` and `Card(vessel)` return core's
  exact session JSON (`SessionCard.JSON`) plus the fields a caller reads without parsing,
  `NeedsYou` included (a question, a pending proposal, or a block).

`moduletest` fakes both: `WithWork`/`WithSessions` replace the in-memory `*moduletest.Work`
and `*moduletest.Sessions`; `host.WorkHooks()`, `RunWorkHooks`, `SessionLister()`,
`SessionOverlays()`, `RestartReasons()`, `SessionAction(verb)`, `DoAction` and `DoUngatedAction` expose what the module registered.
`TrackWork`, `StartWork` and `SetWorkState` write the test database's `vessels` as core
tracks, starts and moves a vessel's work.

#### Inbox buckets and chat notes

`h.Inbox()` and `h.Chats()` reach two things core owns: each person's Inbox, and the
chats vessels host.

**Inbox.** `h.Inbox().Register(src)` adds a bucket to `GET /api/inbox`. An `InboxSource` names its
`Bucket()`: `Key` (`buckets.<key>`) and `Kind` (`InboxItem.Kind`, `counts.<kind>`) are
permanent wire names; `Order` places it among all buckets — core's own are
`moduleapi.CoreInboxBuckets` (`50`, `60`, `80`) plus `AccessRequestInboxBucket` (`15`)
and `PackProposalInboxBucket` (`25`), while core modules register `splits` (`10`),
`write-runs` (`20`), and `mcp` (`30`). A key, kind or order already taken fails the
module. `Items(ctx, req)` returns the rows for `req.Owner` (normalized; `?owner=` lets
it differ from `req.Viewer`), given every vessel in the namespace (`req.Vessels`,
listed once per request): `nil` serializes as `null`, an empty slice as `[]`, and
core stamps each item's `Kind`. Order rows with `moduleapi.SortInboxItems`; format
times with `InboxTime`.

- Sources run concurrently, beside core's own reads, each under a 2 s deadline. An
  error, panic or timeout serves that bucket `null` and nothing else changes; it is
  logged with `module=<id>` and counted.
- A disabled module registers nothing: its key is absent from `buckets` and its kind
  from `counts`. A client treats a missing key as a missing section, not an empty one.
- Core: `gateway/internal/inbox` (`Service`, `Registry`, `Buckets`, whose encoding is
  byte-identical to the fixed struct it replaced); every bucket beyond core's own is a
  module's. The "needs you" rules the Inbox applies are `gateway/internal/attention`.

**Navigation badges.** `h.Navigation().Register(src)` adds a `NavigationSource` to
`GET /api/navigation`: `TabID` is the response key (the nav tab's id, or a key of its own such
as `orders.mine` for a group badge) and `Read` returns a `NavigationBadge` for the viewer
from a count, never by loading the tab's list. Sources run four at a time under 250 ms; an
error, panic or miss leaves that tab `available: false`, which the dashboard shows as no count,
never 0. A disabled module's tabs are absent. Core: `gateway/internal/navigation`.

**Chats.** `h.Chats()` is a `moduleapi.ChatPoint`:

- `Kinds(prefixes...)` claims `ChatAction.Kind` prefixes (`"example"` covers
  `"example.edit"`; kinds persist in chat history, never rename one). Core holds
  `moduleapi.CoreChatKinds`; a prefix someone else holds fails the module. Every note a
  module posts — `PostNote`, a `Noted` describer's, `Note`, `Inject` — must carry a
  claimed kind: modhost drops and logs any other, moduletest panics.
- `Note(ctx, ChatRef{Vessel, SessionKey}, text, action)` posts a system note outside an
  agent request (a decision made on the dashboard). Best-effort.
- `Relay(name, isEcho)` declares a family of prompts the module injects, by a name unique
  in the gateway; `Inject(ctx, to, relay, prompt, shown)` queues `prompt` (its source label is
  the relay's name) only when that relay recognises it. The chat tailer drops the transcript
  echo of every prompt a declared relay recognises, so the prompt never renders; `shown` is
  what the chat shows instead, and the zero value is refused:
  - `Said(turns...)` records each `Turn{Origin, From, Text}` as its sender's message, before the
    prompt is queued (a turn that cannot be recorded queues nothing). `Origin` is `parent`,
    `child`, `peer`, `mcp`, `OriginExternal` (a person outside Poseidon answering over a channel) or `review` (a person's comment
    on a review surface; it never marks the vessel shared). `.WithNote(text, action)` adds a link note.
  - `ShowNote(text, action)` posts a system note after queueing, best-effort.
  - `Unshown(reason)` shows nothing; the reason says where the chat already shows it.
  A module never queues a prompt any other way, and never records a relayed message itself.
- `Share(ctx, to, email)` lets a person view `to`'s chat as its author would share it: a new share is
  view-only, an existing one keeps its role.
- `ArchiveQuiet(ctx, quiet)` archives each chat it names (a run's chat the module spawned) that
  is active and pinned by no one once it had no message for its duration (0: at once), leaving
  out every chat a running module's `Keep(keeper)` returns (a failing keeper archives nothing);
  `Surface(ctx, id)` puts one back in its author's sidebar, unread; `MarkUnreadSince(ctx, id, email, since)`
  makes it unread for one reader unless they read it after `since`; `MarkDone(ctx, id, done)` sets or clears
  the chat's own done flag, the one Mark as done writes. A module never writes `chats`.
- `OnSettled(fn)` adds `fn`'s line to the merged prompt core sends a chat's agent once none of that
  chat's PRs is open and one merged ("" adds none; a panicking line is left out). Registry: `extpoints.Chats`.
- `ImageLinks(fn)` turns a reply's `![alt](ref)` into an image card when a channel posts it to its platform
  (`/agent/chat/stream`, `/agent/chat/post`): `fn(ctx, owner, ref)` returns a public URL the platform may
  fetch, or false to leave the image as text; the first running module's link wins, and a panic
  skips it. The dump links its publishRefs. Registry: `extpoints.Chats`.
- `ImageLink(ctx, ref, image)` is the reader a channel uses: core resolves `ref`'s vessel to its owner
  (the request's own vessel when it names it) and asks the linkers above, so no caller names the owner.
- `Overlay(ChatOverlay{Keys, Read, Facts, Touched, Sidebar})` adds keys to every row of
  `GET /api/sidebar` as its caller sees them (`Read` gets each chat's id and the PRs core knows it opened,
  `[]ChatOverlayRow`, and answers index-aligned; an error leaves the keys and facts out). `Facts` are
  typed sidebar rule facts (`ChatFact{Name, Type, From(row, now)}`, read off the module's own row, undeclared
  keys included), `Touched(row)` adds to a chat's `touched`, and `Sidebar` adds the module's sections
  to Poseidon's own rules (`SidebarRules{Src, Ahead, Behind}`); boot fails on a fact name core or another
  module registered (docs/design/chat.md#the-sidebar-is-placed-by-rules). `Action(verb, h)` serves
  `POST`/`DELETE /api/chats/{id}/<verb>` for a verb in `Paths.ChatActions`, after core resolved the
  chat and checked the caller may read it (viewers included: a chat action is the caller's own);
  core's verbs win, and an off module's verbs answer its stub. Registry: `extpoints.Chats`.
- `OnTurnEnd(hook)` hears each agent that ends its turn in a chat or stops to wait on a person
  (`TurnEnd{ChatID, Title, AuthorEmail, Waiting, Unlisted}`), exactly when that chat goes unread. Hooks run
  one after another after the vessel's `turn.ended` event is answered, for at most 30 s in all;
  a panic costs only its own hook (`agentapi/turnend.go`).
- `Fork(ctx, from, ForkOptions{Title, Unlisted})` opens a chat on `from`'s vessel that continues a copy
  of its conversation, authored by its author and nested under it; its agent starts on the first
  `Inject`. `ErrNotForkable` for a chat with no Claude Code session. An unlisted chat is in no list
  (`chats.unlisted`) and raises no push, yet opens by link for whoever may open its parent.
- A disabled module claims and declares nothing. One that fails after committing them
  (at mount, or a later commit step) gives its prefixes and relays back
  (`agentapi.ChatPoint.Withdraw`): its notes are dropped, and an echo of a prompt it
  injected before this boot renders as a user turn, as for a disabled module.
- Core: `agentapi.ChatPoint`, built in `gateway/server/chats.go`; every relay is a module's.

**Channels.** A channel carries one chat source (`chats.source`) that lives outside the dashboard.
`h.Channels().Claim(source, ch)` makes `ch` (`moduleapi.Channel`) its one channel; a module claims one
source, and a source someone else holds, or `dashboard`, fails the module. Core dispatches every per-chat
call by the chat's source to the running channel (`extpoints.Channels`, timed under point `channel`, a panic
costing only that call): `Reply` (`/agent/chat/stream`; the channel links images itself through
`ChatPoint.ImageLink`), `Notify` (a `turn.waiting` event, PR merged, PR problem), `Link` (`threadUrl`) and
`AcceptsDashboard`, one call per channel for a page of chats (`detached`).
A chat no running channel carries answers `moduleapi.ErrNoChannel`: no link, never detached, its pings
skipped. A chat detached from its channel gets no `Notify`: a PR notice is recorded in its transcript instead.
A reply or ping whose detached state cannot be read posts to the channel. A channel without a
`Replier` links and detaches but delivers nothing.
A person's turn comes in through `h.Inbound()` (`moduleapi.InboundPoint`; core's is `gateway/internal/inbound`):
`Host` opens or finds the chat by `(source, key)` and names its vessel, `StoreFile` keeps a posted file as a
`moduleapi.PromptFile`, `Record` stores the turn under its author and binds its files, and `Deliver` starts or
wakes the vessel with the prompt (`WithFiles` adds the note naming each file's path). The router keys a chat's vessel the same way
(`chatsession.Origin`): `chat-source` and `chat-key` carry them, and the key's halves around its first `|`
fill the `chat-space`/`chat-thread` annotations the operator streams by (a vessel without `chat-source` falls back to
`chatsession.UnlabeledSource`, keyed `<space>|<thread>`).

`moduletest` records both: `host.InboxSources()`, `host.InboxItems(ctx, key, req)`,
`host.ChatNotes()`, `host.Injected()`, `host.RelayEcho(text)`, `host.ArchivedChats()`,
`host.SurfacedChats()`, `host.UnreadMarks()`, `host.DoneMarks()`, `host.ChatShares()`, `host.SettledLines(ctx, to)`, `host.ImageLink(ctx, owner, ref)`, `host.Channel(source)`,
`host.ChatOverlay(ctx, v, rows)`, `host.ChatFacts(ctx, v, rows, now)`, `host.Kept(ctx, ids)`, `host.EndTurn(ctx, ev)` and
`host.DoChatAction(v, method, verb, chat, body)` (under `WithDB` archiving, surfacing, unread and done marks also
change the test database),
and panics where the gateway would refuse. `*moduletest.Inbound` (`WithInbound`) keeps chats in memory
and records what `Record` and `Deliver` got (`Recorded()`, `Delivered()`).

#### VCS events and cluster access

`h.VCS()`, `h.Cluster()`, `h.GitHub()` and `h.VCSProvider()` reach the version-control
events core hears, its PR tracking and the cluster it runs vessels in.

**Events** (`moduleapi.VCS`; core's bus is `pkg/vcsbus`). The `github` module's webhook and
its external-PR sweeper (`prsync`, which polls PRs outside the App's organization) publish
`PREvent`, `PushEvent`, `ReviewEvent`, `ReadyForReviewEvent`, `CommentEvent` and
`CheckSuiteEvent`; core publishes `PRLinked` when a vessel links a PR (`/agent/pr`,
`/agent/pr/open`, which adds the `WaitsFor` it requires and offers it to `ClaimPRWaits`: vcs-provider.md), and `PRRecorded` whenever it records a PR's state on the chat that opened it
(`Was` its state before, `PRs` every PR of that chat after; `moduleapi.Settled(PRs)`), and no module can. Subscribe in `Provision` with `OnPR`, `OnPush`, …;
a call later panics.

- Subscribers run one after another in subscription order — core's first (vessel PR
  tracking), then modules' in boot order — and each runs even when
  an earlier one failed or panicked; the publisher gets their errors joined.
- An `OnComment` subscriber reports whether it handed the comment to a vessel; when none
  did, the webhook summons a new vessel for an `@poseidon` mention.
- `ClaimReviews` and `ClaimComments` run before every subscriber: a claimer that answers the event
  itself returns true, and the subscribers hear it with `Claimed` set (core then records it in the
  opening chat without waking it).
- A disabled module subscribes nothing, and one that failed (provisioning or mounting)
  hears nothing.
- The webhook publishes a completed `check_suite` only while something hears check suites,
  so without a subscriber it answers as before. Renovate triage, in the `github` module (opt-in),
  is its subscriber; `POSEIDON_RENOVATE_BOT_LOGIN` lists the bots whose PRs it covers.
  It starts a second session on a PR only once the first one's vessel is gone or failed; until then
  a later red commit reaches that session as `VCSProvider.Alert`, which a PR-tracking module raises.
- Publishing is the provider adapter's job (the `github` module): a published
  `PREvent` moves work-state and wakes vessels exactly as a webhook's does. With that
  module off, core tracks PRs from what vessels report (`/agent/pr`, `/agent/pr/open`).
- Core: `gateway/internal/prlink` (which vessel opened which PR, its work-state, the
  prompts it injects; a new prompt's opening goes into `agentapi.isRelayPromptEcho`),
  subscribed in `gateway/server/vcs.go` (`subscribeCoreVCS`).

**Cluster** (`moduleapi.Cluster`; core's is `vessel.Cluster`). `Client()` is the
gateway's controller-runtime client: a read keyed in `SessionsNamespace()` (vessels, their
pods, module workloads).
A module's client refuses every Secret, read or write, with a Forbidden error
(`internal/k8sguard`): the gateway's namespace holds every person's credentials and the
sessions namespace each vessel's agent token, so per-person secrets go through
`h.Vault()` and anything else needs a typed core seam. Write a Vessel annotation through
`h.Sessions().SetAnnotation` (owned keys only), not the client, which also refuses deleting a
Vessel (one or all): end one through `h.Sessions().Delete`. `ControlPlaneNamespace()`
names the gateway's own namespace. `Vessel(ctx, name)` returns a `VesselInfo` (owner,
parent, feature tree, phase, session URL, busy, queued prompts, labels, annotations) without the CRD
types; `ok` is false when no vessel has the name. `PodLogs` streams a container's log
from a pod in the sessions namespace, or in a namespace the module runs pods in (`Manifest.NamespaceEnv`, via
`k8sguard.Cluster`); any other is Forbidden, and it answers `ErrNoPodLogs` on a gateway without a log
reader. `NodeStats` is a node kubelet's read-only `/stats/summary` (RBAC `nodes/stats`, never
`nodes/proxy`), on the gateway's own token; `ErrNoNodeStats` without a kubelet transport. Beyond Secrets, what the client may touch is the gateway's RBAC in Helm.

**Version control** (`pkg/vcsapi`). `vcsapi.Of(h.Services())` is the active provider module's
`Provider` (`Reader`, `Person`, `Tokens`, `RepoWriter`, `CI`, `Deployments`, `Capabilities`), or
`vcsapi.None` when none runs; a module names no provider. What a provider keeps per person (a file's
Viewed mark) goes through `Person()`, never the provider's own token: see "Acting with a person's own account".

**The provider adapter** (`moduleapi.VCSProvider`; core's is `gateway/server/vcs.go`).
`h.VCSProvider()` is what core lends the module that adapts a version-control provider
beyond the bus, so no module reads `prs` or another core table:

- `Summon` starts a webhook summon's vessel (`Router.CreateNew`: a `session-` vessel
  labelled `source: github`, tracked work from its first prompt), which the Spawner cannot yet;
  `LinkSpawned` links it to the PR it was summoned onto.
- `TrackedPRs` lists the PRs vessels track, by repo or outside an org (the conflict
  re-check, the sweeper); `Alert` hands core a PR gone red (CI, conflicts), which wakes the
  owning chat with a fix prompt when the module's `ClaimFix` grants one, records it in the
  chat and pings its channel thread.
- `HearsCheckSuites` says whether
  anything on the bus wants completed check suites.
- `ResolvePRs(fn)`, one module at most, answers core's draft-PR Inbox bucket: a draft
  `fn` places merged, closed or out of draft leaves it. Without one (the module off, or
  with neither a database nor a token) the bucket trusts what vessels reported. It is
  withdrawn with its module and timed under point `inbox`.

`moduletest`: `host.VCSBus()` is the bus behind `h.VCS()` — publish on it to drive the
module's subscribers (`PublishPRLinked` and `PublishPRRecorded` included), and `host.Published()` lists what the
module published. `WithVCS`, `WithCluster(&moduletest.Cluster{K8s, Vessels})` and
`WithVCSService(provider)` replace the defaults: a fresh bus, an empty fake client in namespace
`poseidon` (behind the same Secret refusal), and `vcsapi.None`. The fake `Cluster`'s `Logs`
(`"namespace/pod/container"` → text) is what `PodLogs` streams; nil answers `ErrNoPodLogs`.
`WithVCSProvider` replaces the `*moduletest.VCSProvider` fake (`Tracked`, `Logins`, `Strict`;
`Summons()`, `Links()`, `Alerts()`), and `host.PRResolver()` is what the module passed to `ResolvePRs`.

#### Credentials, the sidecar surface and host routing

The seams a module needs to hold people's credentials or serve something other than the four
surfaces. Each one keeps a security property core used to keep by construction:

- **`h.Sidecar(auth)` is a fifth surface** for the module's own process in a vessel pod (the
  write-run runner). Its prefixes sit at the root (`Paths.Sidecar: ["/runner"]`, outside every
  other surface's root); each route is served through `moduleapi.SidecarHandler`, which answers
  `401` with `auth`'s error and hands the handler only `Viewer{Surface: SurfaceSidecar, Vessel}`.
  No core auth ever sits in front of it, and a route cannot be registered without `auth`. The
  `write-runs` module's `/runner/*` is the one user; its `runner_routes_test.go` fails on any
  other wrapper there, and `gateway/server/runner_test.go` on an agent token getting through, on a
  core route under `/runner` and on a package outside the module's runs code naming the run
  credentials' directory.
- **`h.Runners()` is core's half of that runner** (`moduleapi.Runners`, `runnerapi.Runners` in core):
  `Authenticate` is the `SidecarAuth` that takes only a vessel's runner token (a projected
  ServiceAccount token core checks with a TokenReview), `Enabled` reads `spec.runnerEnabled`,
  `Dispatch` queues a started run on `Status.PendingRuns` (waking the pod) and `Heartbeat` stamps
  `Status.RunHeartbeat`.
- **`h.Vessels().OnCreate(fn)`** runs on every vessel core builds across its four create paths
  (`vesselhooks.Hooks.New` in `gateway/internal/vessel/{intents,router}.go` and `gateway/internal/web/sessions.go`). A hook can only switch a capability on (`VesselCreate.Runner`, the
  write-run sidecar, or a stored key kind in `VesselCreate.Keys`, mounted when the owner or the
  deployment has one and never a refusal); a panic costs only its own say, and a failed module's
  hooks are withdrawn. The `write-runs` module's hook gives every new vessel the runner; the
  `openrouter` module's gives it the OpenRouter key, for its tools. **`h.Vessels().OnStop(fn)`** runs
  each time the status projector sees a vessel asleep or failed, or its CR deleted (a routine run
  finishing); it repeats for the same vessel, so `fn` must be idempotent.
- **`h.Vault()` keeps per-person secrets** (OAuth grants) as Secrets in the gateway's namespace,
  named `poseidon-<kind>-<sha256(email)[:16]>` and labelled with the module. It never reads,
  replaces or deletes a Secret it did not write (`ErrVaultForeign`); a replace needs the version
  its `Get` returned (`ErrVaultConflict`). A module gets no raw Secret access: `h.Cluster()`'s
  client refuses Secrets.
- **`h.PersonCredentials()` keeps a module's keys in each person's credential Secret** (`usercreds`), beside
  core's, where grants made before the module existed already sit: every key starts with `<module id>-`, and
  core refuses any other, any compiled-in module's `Manifest.CredentialKinds` env key, and the
  whole scope (a panic in Provision) when `<id>-` starts another compiled-in module's id (`acme` and
  `acme-export`). By user id (`ByUser`, `BySecret`, `Mutate`); `Mutate` creates the Secret labelled with the
  user id, retries on a conflict, and a Secret left empty is deleted. A new grant belongs in `h.Vault()`,
  whose Secrets no pod mounts; a module uses this only when its grants predate it.
- **`Manifest.CredentialKinds` lets people store a key in Settings → Credentials** — its env key, prefix, the one
  host `h.Agents().Send` sends it to, whether an admin may share it, and its keys in both credential statuses.
- **`h.Credentials().Overlay(o)` adds top-level keys to `GET /api/user/credentials`**, as a chat overlay
  does to the chat list: boot fails the module on a key a compiled-in module's `CredentialKinds` writes (its
  status or hint key) or another module's overlay key, and an overlay that errs, panics, or leaves a key nil or undeclared adds nothing.
- **Acting with a person's own account**: `h.ChatAuthors()` (who opened a vessel's chat, its
  latest messages, its messages after a seq by chats.id (`Messages`, also once the vessel is gone), its chats.id, whether a person may open it as `/api/chats/{id}` decides, `CanOpen`, and may also act in it, `CanSend`, which a viewer may not, and whether nobody but its owner reaches any chat of its vessel, `ReachesOnly`), `h.PackMCP()` (the MCP servers a vessel's or a person's packs ship, with
  poseidon-init's precedence) and `h.Secrets()` (which env vars a person's sessions get, names
  only, never a value). `vcsapi.Of(h.Services()).Person().Account(ctx, userID)` is the VCS account that person
  connected in Settings; the module never sees the token. Call it only for the person the request acts for (the signed-in viewer). It answers
  `vcsapi.ErrNotConnected` (nothing connected, or nobody signed in) and `vcsapi.ErrReconnect` (a
  grant that can no longer be renewed) so the UI can say which; any other error is transient.
- **`h.Hosts()` serves the module's own host** before the gateway's mux: `Host(host, h)` takes
  every path but `/auth/`, `Path(host, path, h)` one path and wins over `Host`. The gateway's
  public host, in-cluster names (`*.svc`, `*.local`), single-label names and addresses are refused,
  as is a host someone else holds. `h.Identity()` says who sent such a request (`SessionUser`,
  `BearerVessel`, `SignInRequired`) without the module importing `auth` or `agentapi`, and
  `SigningKey(purpose)` signs a capability the module mints itself (the dump's read grants). A host the
  module serves whole (`Host`) and reads from its env goes in `Manifest.HostEnv` too: while the module
  is disabled or failed, modhost answers that host (`/auth/` aside) with the stub its prefixes answer
  with. A `Path` host may be shared (the MCP redirect's is the webhook ingress host), so it stays out
  of `HostEnv` and its path must be one of the module's own prefixes, whose stub answers it on any host.
- **`h.Public()` is a sixth surface** for a path on the gateway's own host that people and vessels
  reach without core auth (the file dump's `/dump/`, whose public objects need no sign-in): prefixes
  at the root (`Paths.Public: ["/dump"]`), no Viewer, and the module gates each request through
  `h.Identity()`. It is stubbed like any other surface while the module is off.
- **`h.Fanout()` relays live events between gateway replicas** over Postgres LISTEN/NOTIFY,
  topics scoped to the module. A hub that serves SSE publishes through it, so a viewer on
  another pod sees the event. Best-effort: payloads over
  `moduleapi.MaxFanoutPayload` stay local, so keep a poll behind it.
- **`h.Person()` acts for one person outside a browser** (an MCP client they connected): their
  chat list and chats in the sidebar's state, search, transcript, Inbox, and prompt, answer,
  interrupt and mark-done. Every call first checks `Allowed` (a known person with access, not
  shut out by maintenance), then the chat's own grant without the admin pass, and refuses what
  only the person may do in the dashboard (a plan or relayed dialog to approve, credentials to
  claim) with `ErrNeedsDashboard`; prompts and answers record as the person's turn with origin
  `mcp` and the client's name.
- **`h.Memory()` is each person's Claude Code auto-memory** (`memory/<user id>` pack): `Owners`
  with their newest revision, `Read`, and `Rewrite` from a base revision, refused with
  `ErrMemoryMoved` when a path it touches changed after that base, which the `memory` module's sync, Settings › You and dream use.

`moduletest` fakes them all: `host.Sidecar` routes go through the module's own auth,
`Public` ones take a nil Viewer, a `*moduletest.Runners` (`WithRunners`) checks `Tokens` and
records `Dispatched` and `Heartbeats`, `host.CreateVessel` and `host.StopVessel` run the vessel
hooks, an in-memory `Vault` keeps the gateway's rules (`Foreign` plants a Secret the module did
not write), `PersonCredentials` is an in-memory `*PersonKeys` with the prefix rule, `host.CredentialStatus(v)` runs the
credentials overlays, and `Authors`, `PackServers`, `SecretNames` and `Identity` stand in for the rest
(`WithVault`, `WithChatAuthors`, `WithPackMCP`, `WithSecrets`, `WithIdentity`); `host.Do`
serves host routes by the target's host.

#### Agents: providers, harnesses and model families

Core serves no agent itself: every harness, Claude Code included, is a module. The `claude` module
serves Claude Code on Anthropic: harness `claude`, `claude-*` models and each person's Claude tokens with one default;
while it is on every vessel mounts its owner's token (titles, suggestions), but only a Claude vessel
requires one. The native provider (`moduleapi.NativeProvider`, written as `claude`, `native` accepted: ask `moduleapi.IsNativeProvider`)
means a harness reaching its model through no provider proxy and is never refused. The `openrouter` module serves OpenCode (harness `opencode`) on
`openrouter/` models and offers that prefix and the key's refusal to other harness modules (`pkg/openrouterapi`).
Every other harness is an out-of-tree module (for example a Codex module). A module declares what it brings in `Manifest.Agents` (`moduleapi.AgentIDs`): `Providers` (`spec.provider` values), `Harnesses`
(`spec.harness` values) and `ModelPrefixes` (`"openrouter/"` claims every id starting with it). Ids
are written onto Vessel CRs, so they are permanent. Two compiled-in modules claiming one id is a
boot error; a module claiming an id core still serves fails. `POSEIDON_DEFAULT_HARNESS`
(`gateway.defaultHarness`, `claude` by default while `modules.claude` is on) is what a fresh spawn naming
no harness runs, and unset such a spawn is refused; resumes and splits keep theirs. Every vessel names its harness.

- **Core's registry** (`gateway/internal/agents`) is asked by every spawn surface after its own
  parsing: `Check(AgentSelection)` refuses an id whose module is switched off with
  `400 module_disabled`, one whose module failed with `503 module_unavailable`, and an id nobody
  declares with `400 invalid_provider`/`invalid_harness`, each message naming the module. Each
  surface answers in its own shape: dashboard `POST /api/sessions` as
  `{"error":"<code>","message":"…"}`, the Spawner as that `*moduleapi.SpawnError`, and an approved split
  (`vessel.Router.ValidateSubtask` before any child spawns) as `400 bad_subtask` whose message
  carries the module's. Core never asks whether a module is enabled: modhost declares every
  compiled-in module's ids with its live status.
- **Keys.** `h.Agents().Keys(fn)` names the model API keys a vessel on one of the module's ids
  mounts (`[]AgentKey{Kind, Label, Missing}`); core resolves each from what it stores
  (`usercreds.AgentKeyRef`: the owner's own, else the deployment's shared one), merges it into
  the vessel's credential refs, and answers `Missing` when neither exists. `fn` gets the
  `SpawnVia` (dashboard, spawner, decomposition) so a module keeps each surface's wording.
  The module never sees a key and cannot name a Secret.
- **Mounts.** `h.Agents().Mounts(fn)` picks which of the module's own keys in the owner's credential
  Secret (`h.PersonCredentials()`) a vessel mounts, each as the env var it maps to; core reads the keys,
  asks `fn` for every vessel while the module is on, and builds the `CredentialRef`. `Choice` is the entry
  a person picked for this module (`POST /api/sessions/{id}/credentials`, `{module, tokenId}`), set on its
  hook alone; `Mounted` is what the vessel mounts from that person's Secret now (env var → data key, nil
  on a spawn), so a re-mount for another module's switch keeps this one's pin. A refusal counts only for a
  vessel on one of the module's ids (`Own`) or for the module a choice names. The `claude` module's token
  list is one.
- **Logins.** `h.Sessions().Logins(fn)` lists the agent logins of the module's a vessel mounts on one
  session's own card (`moduleapi.Login`, `main` for the one its harness and model spend); the dashboard's
  module offers `loginSwitch` to switch one ([model-and-credentials](./model-and-credentials.md)).
- **Reports.** `h.Agents().Reports(fn)` hears each `turn.ended` and `turn.failed` event of a vessel on the
  module's harness: whether it ended the turn, its reason and error kind, and its `rateLimits` unread.
- **Send.** `h.Agents().Send(ctx, kind, owner, req)` sends a module's own request (say `acme`'s
  `/agent/acme/search`) to that kind's host with the key the owner's vessels would mount;
  core attaches it (`usercreds.Store.Send`) and refuses any other host before reading the key.
- **Harness descriptors.** `Manifest.Harnesses` describes each harness `Agents.Harnesses` lists
  (`moduleapi.Harness`): default model and provider, the providers it pairs with, `ValidateModel`,
  its operator `Adapter` (whose `Fork`/`Rewind` hooks are the fork/rewind caps), tool names for the chat's tool log, the transcript stores a whole fork carries,
  and the env names no secret layer may set. Every spawn surface, `tooluse`, `secrets`, fork/rewind
  and the `transcripts` module read them through `gateway/internal/agents` (`h.Agents().Harness`
  for a module); an id no compiled module describes has no descriptor and is refused. `ChatFiles`
  says what a fork of one chat carries of its vessel's snapshot.
- **What stays core's:** the CRD's provider/harness id patterns, `pkg/vesselspec`'s parsing, the
  operator's seams (`harness.Pane`/`Protocol`, `PodEnver`, `UserOnlyEnver`), the vessel image,
  the key storage (`usercreds`, `/api/user/credentials`, `/api/shared/credentials`) and the
  platform's own reserved env names (`secrets/layer.go`).
- **A vessel already running** on a module's agent keeps running when the module is switched
  off: nothing stops it, its CR keeps its mounts. What it fetches from the module's routes at
  runtime (a token broker's route) answers `404 module_disabled` from then on, so it fails at its next
  token refresh. A vessel whose key is a credential ref to core's Secret fetches nothing, so it keeps
  working, wakes included, until the key is removed.

`moduletest`: `host.AgentKeys(sel, via)` runs the module's keys hooks the way core asks them
(only for a selection naming its ids); registering keys without declaring `Manifest.Agents`, or
outside Provision, panics.

### Boot order

1. Decide the enabled set (below). Unknown ids in the env are logged and ignored; a
   module whose required module is off is off too; a `Requires` cycle is a boot error.
2. Core migrations, then each enabled module's migrations in `Requires` order (ties
   keep registry order). `DATABASE_DISABLE_AUTOMIGRATE` skips both.
3. Build core's stores and services, then `Provision` each enabled module in `Requires`
   order — before any worker starts or a route is mounted (`gateway/server/bootorder_test.go`).
   Its routes and workers take effect only if it returns nil and does not panic.
4. After core registered its routes, mount the modules' routes behind the surfaces'
   auth, and stubs; then start their workers. Workers, core's and the modules', run
   only on the replica holding the `poseidon-gateway-workers` Lease (`internal/leader`),
   so a loop never runs twice. A worker stops when that replica loses the Lease or
   shuts down; one that panics or returns before then is logged and restarted, backing
   off from a second to a minute.

A feature module that fails to migrate, provision (a panic included) or mount — or
requires one that did — is logged, counted in `poseidon.modules.failed{module,stage}`
(the pod still goes Ready, so alert on it), reported as `failed` by `/api/modules`, and its
prefixes answer `503 {"error":"module_unavailable","module":"<id>"}` — vessel
orchestration keeps running. A registration mistake (a path outside `Paths`, a
missing note decision) is such a provision failure in the gateway; `moduletest`
panics on it, and `go test ./gateway/modules/` provisions every compiled-in module with
no env and no database. A registration behind an env var or the database is checked only
by the module's own `WithEnv`/`WithDB` test, so each such branch needs one.

## Enabled or not

Every deployment names the modules it runs. Helm `modules.<id>.enabled` renders one comma list
on the gateway, `POSEIDON_MODULES_ENABLED`: each key set to `enabled: true`. Every other key
(`enabled: false`, `{}`, a key without `enabled`, one set to `null`, which Helm deletes) is left
out, so that module is off, unless `modules.preset` names it: `core` runs `transcripts` and `dump`,
whose chart default is `{}` for that reason, and an explicit `enabled` still wins. Every other
compiled-in module's chart default (including `claude`) is `enabled: false`. A module's `env` and `envFrom` lists reach
the gateway container only while it runs; `gateway.extraEnv`, `extraVolumes` and
`extraVolumeMounts` reach it always. A module that is not a map (`<id>: false`) or a hook key of the
wrong type (`enabled: "false"`) fails the values schema; `modules_chart_test.go` pins what each shape runs. Other keys
under `modules.<id>` belong to the chart that ships the module, which closes its block with the hook keys
`hack/gen-module-schema` prints (the schemas once under `definitions`, a `$ref` per key) and so rejects the keys it does not read. An id `modules.compiled` does not list fails
the render, so a misspelt module or one no image carries never deploys silently.

Every other piece of a module's deploy config also lives under `modules.<id>`, and the chart that ships the
module renders it: core's chart for core's modules, and an out-of-tree repository's own chart for its modules
(ADR 0004). Core's chart reads only the module hooks (`env`, `envFrom`, `volumes`, `volumeMounts`,
`vessel.env`, `connectors`, `externalPaths`, `init`), and `namedInTemplates` in `gateway/modules/modules_test.go` holds the few
places its templates still name a module. A core module's own hooks are `helm/poseidon/files/hooks/<id>.yaml`, and
`files/presets.yaml` lists what `modules.preset` switches on. A module's env is one list: its settings, its hook's `env` and
the deployment's `modules.<id>.env`. An entry two of them share renders once, and one variable with two values fails the
render naming both places; the same holds for `vessel.env` and `operator.env`, for what `init.env` adds to the module's env, and between modules, `gateway.extraEnv` and
`vessel.extraEnv`. `externalExactPaths` is the union of both. Any other hook key is rendered or written by hand, never both. `init.command` runs `<id>-init` on the
gateway image before the gateway starts, with the module's `env`/`envFrom` plus `init.env`/`init.envFrom`, which reach
no other container, so a migration login never reaches the gateway container. The gateway and operator Deployments name the
ConfigMaps their module hooks load in `configmap.reloader.stakater.com/reload`: no checksum can see a ConfigMap
another chart renders, so install [Reloader](https://github.com/stakater/Reloader) to roll them when one changes
(with `reloadOnCreate`, so a ConfigMap created after the pods started counts too). `externalPaths` adds path prefixes to the external ingress host,
routed to the gateway. Never add a `gateway.<feature>` or `vessel.<feature>` key
for a module; the ones still there are being moved out.

A module runs exactly when `ENABLED` lists it (and every module it `Requires` runs): an unknown id
is logged and ignored, and an unset or empty `ENABLED` runs no module (the gateway logs one
warning naming the variable). Outside Helm, set the list yourself: `.env.example` lists every
compiled-in module, and `modules_test.go` fails when it misses one.

A module an image adds stays off until the deployment's values list it with `enabled: true`
(`.claude/skills/add-module/SKILL.md`, step 10); an extracted feature's line goes into
your deployment's values before the image that moves it, or the deploy drops it. Before merging a change that
adds a module, run `TestEveryDeploymentNamesEveryModule` against each deployment's values file (`POSEIDON_DEPLOY_VALUES`): it fails on a
compiled-in id a deployment's values do not name.

A compiled-in but disabled module has:

| Surface | Behaviour |
|---|---|
| Routes | Every declared prefix and its subtree answer `404 {"error":"module_disabled","module":"<id>"}`, without auth — required, because `/` serves the SPA and would otherwise answer 200 with HTML; so does each host its `HostEnv` names |
| Workers | Not started |
| Core | Calls nothing of the module: it reads only contributions of `ok` modules, and never asks `enabled("x")` |
| Agents | A spawn naming one of its `Manifest.Agents` ids is refused with `module_disabled` (`module_unavailable` while failed) in that surface's shape (see Agents above; a split answers `400 bad_subtask`); vessels already on it keep running |
| UI | Absent from the runtime config, so no tab; old chat notes keep its icon; its routes render "This module is not enabled on this deployment" |
| Data | Untouched. Disabling never drops a schema; re-enabling runs pending migrations |

The SPA learns the enabled set from the `modules` list in the runtime config the
gateway injects into `index.html` (`gateway/internal/web/static.go`; always a list,
failed modules included; without one no module is on), and `GET /api/modules` serves
`[{id, title, owners, enabled, status}]` with status `ok`, `disabled` or `failed`.

## Database: one schema per module

The host creates `<schema>` when it does not exist (under an advisory lock, so
replicas do not race) and then runs golang-migrate over the module's `Migrations` with
its own `<schema>.schema_migrations` table (`-` in an id becomes `_`). Streams lock
independently. The DB side is `gateway/internal/db/modules.go`.

- **Schema creation needs CREATE on the database** — even `CREATE SCHEMA IF NOT EXISTS`
  for a schema that exists. The host skips the statement when the schema is there, so a
  gateway role without that privilege works once a DBA ran
  `CREATE SCHEMA <schema> AUTHORIZATION <gateway role>`. A migration therefore never
  creates its schema (`modules_test.go` fails on one that does); the module's
  `sqlc_schema.sql`, listed first in its sqlc block, declares it to sqlc alone.
- **Unqualified names land in the module's schema**: the migration connection's
  `search_path` is `<schema>, public`. Queries still name their tables schema-qualified.
- **A migration never wedges the module**: each file runs under a 10 s `lock_timeout`
  (a lock it cannot get fails the file rather than queueing that table's live queries
  behind it) and is retried up to three times; a version a failed or killed run left
  dirty is forced back and run once more. So a module migration must be safe to re-run
  after it failed — `IF NOT EXISTS`, guarded `DO` blocks — and run as one transaction:
  no `CONCURRENTLY`, `VACUUM` or `BEGIN`/`COMMIT` (`modules_test.go` fails on them).
  `/health` reports each enabled module's version and dirty flag under `modules`.
  Core's migrations get the same dirty recovery, so they run as one transaction too.
- **A database ahead of the build boots.** A clean stream (core or module) whose version is
  above the newest file this image carries is left alone, logged, and counted in
  `poseidon.db.migrations.ahead{stream}`, so reverting a PR that added a migration deploys; a
  dirty one still fails.

- Foreign keys from a module to core (`users`, `chats`) are allowed; core → module and module → module are not (`modules_test.go` checks a booted database). `DROP SCHEMA <id> CASCADE` therefore touches nothing of core.
- **Module SQL reads tracked work through core's `public.work_v` view** rather than `vessels` or `users` directly. `public.work_v` columns are only ever appended (`gateway/internal/db/featureviews_test.go` pins them), it takes no `boundaries.todo` line, and it is read-only: a module mutates tracked work through `h.Work()`.
- Module queries are schema-qualified and generated by the module's own `sqlc.yaml` block, whose schema is only that module's migrations — a join into another schema fails `sqlc generate`, which CI runs (`make sqlc-diff`). sqlc names a non-`public` table's struct `<Schema><Table>`; the block's `rename` restores the short name.
- **Adopting a table that already lives in `public`** is one migration: a `DO` block that, when `pg_tables` lists `public.x`, moves it with `ALTER TABLE public.x SET SCHEMA <id>`, and raises when `x` is a table in any other schema rather than serve an empty new one beside it; then `CREATE TABLE IF NOT EXISTS <id>.x` with the current DDL for fresh databases. `SET SCHEMA` keeps indexes, constraints, sequences and object ids, so data and foreign keys survive. Nothing is left in `public`: no view, no trigger, no follow-up migration (`schema_test.go` fails on a view outside a module schema that reads its tables). A fresh database never has the table in `public`: core's migrations start from one baseline (`000150_baseline`) that holds only core's own tables, so the module's `CREATE TABLE` builds it, and the `DO` block moves tables only on databases that predate the baseline. A future move of a table the baseline creates adds a sqlc-only file to core's `schema:` list in `sqlc.yaml` that drops it, so core's generated code forgets it.
- **Core's own module streams start from a baseline too** (`migrations/<latest>_baseline.up.sql`): a stream migrated short of it (`requireBaseline`), or a never-migrated one whose baseline tables are already in `public` (`refuseHistoryBeforeBaseline`, checked before anything runs), marks the module failed rather than migrate a history this build does not carry. These refusals name a core release, so they apply only to modules compiled from core (`MigrateCoreSchema`); any other module short of its oldest migration is refused without one. A stream left dirty at the baseline version with its tables in place fails the same way; a baseline that failed by itself left nothing and re-runs. Tables left by modules you no longer run may remain in their schemas; that is expected.
- **Testing a module's migrations**: `moduletest.DropSchema(t, pool, schema)` drops the module's schema so `moduletest.Migrate` builds it as on a fresh database, and `moduletest.Count` reads one number; `schema_test.go` requires each adopting file to raise `x exists outside public and <id>; move it by hand`, and checks that it does after moving the adopted table into a stray schema.
- **Moving a core table's columns** is the same single step: one module migration takes the table's lock first, copies the columns into the module's table and drops them (dropping a column drops its foreign keys with it), then drops the columns in the sqlc-only file above. It runs only where the module is on, so a deployment without the module keeps the columns untouched until it switches the module on; reverting such a move requires running the module's down migration by hand because `search_path` reaches moved tables, not dropped columns.
- **Unqualified names reach moved tables.** After migrating, the host appends every compiled-in module schema to the `search_path` the gateway role gets in its database (`ALTER ROLE <role> IN DATABASE <db> SET`), keeping what the role already had (`"$user", public` by default, or an operator's `public, extensions`). SQL run as that role that names a moved table unqualified finds `<id>.x`; `public` comes first, so core's `schema_migrations` still wins. The host then checks a new connection sees the schemas and logs an error if not (a `search_path` in `DATABASE_URL` overrides the role's); `/health` reports the outcome as `moduleSearchPath` (`ok` or `failed`, the reason only in the logs) and is `degraded` unless it is `ok`. Only new connections read the setting.

## The UI contract (`frontend/src/modules`)

```ts
const RunsPage = lazyPage(() => import('./RunsPage').then((m) => m.RunsPage))

export default defineModule({
  id: 'write-runs',                  // = the Go manifest id
  title: 'Write runs',
  routes: [{ path: 'runs', element: <RunsPage /> }],
  navTabs: [{ id: 'runs', label: 'Write runs', path: '/runs', icon: Terminal,
              match: ['/runs'], group: 'inbox', badge: useRunsBadge }],
  actionIcons: { run: Play },        // chat action-note kind prefix → icon
})
```

A route's page is a `lazyPage` (`lib/lazyPage.ts`), so the first bundle holds only the shell and
the chat: its code loads with the route, starts loading when a pointer or focus reaches a link to
it, and the previous page stays on screen meanwhile (the router navigates in a transition, under
one `Suspense` in `App.tsx`).

Core keeps the built-in groups in rail order. Within a group, core tabs come first,
then module tabs by ascending numeric `order`. Ties and tabs without an order keep
registry order, with unranked tabs last. Custom groups keep first appearance and
use `groupLabel` and `groupIcon` when supplied. A tab's optional `badge`
is a hook `useNavBadges` calls on every render (the enabled set is fixed per page
load, so hook order holds) for the count beside it — `useNavigationBadge(key)`, reading the
navigation snapshot, so no page other than the tab's own polls its list (a module may
except its own tab once its snapshot count is above zero, so the rail can track per-item
acknowledgements); its `groupBadge`, a hook too, adds
what waits on the viewer to its group's badge (a module's own gated runs on Ops; a
highlight alone, as Write runs lights the Inbox group, leaves the group's count as it is). Tab
ids are localStorage keys — never rename one; a disabled module's hidden-tab choice
is kept for when it returns. `enabledModules()` filters `registry.ts` (`MODULES`, which `modules/install.ts` fills from `virtual:poseidon/modules`;
`main.tsx`, the Storybook preview and a test that needs the modules import it first) by the runtime
config's `modules` (none without it: `npm run dev` injects the ids its local gateway's
`/api/modules` reports enabled, or every compiled-in one until that gateway answers; the mock,
Storybook and `src/test/setup.ts` list every compiled-in module); `modules/routes.tsx` turns them into routes, and `ActionNote` merges
their icons and `actionNotes`: a full kind's (`mcp.applied`) icon, tint and tooltip from
every compiled-in module, and its `detail`, opened in place behind "Show <noun>", only
from enabled ones. Core reads the registry on first use, never while a file loads: a module
page may embed core UI (a chat transcript) whose files reach the registry before it
has initialised, and `modules/registryLoad.test.ts` fails on a load-time read. The registry never loads the
modules itself: a module imports `@poseidon/dashboard/sdk`, and `sdk/registry.test.ts` fails if that reaches them. A
module's hooks live in `frontend/src/modules/<id>/api.ts` and its wire types in an
import-free `types.ts` (the mock gateway imports them), not in the shared
`api/hooks.ts` and `api/types.ts`. Its mock routes and seed data live in its `mock.ts`, which imports
only `./types` and is passed via `MockModules` to `buildDashboardConfig(..., mocks)` (`@poseidon/dashboard/vite-config`)
and `createStorybookConfig({ mocks })` (`@poseidon/dashboard/storybook-config`); in dev/Storybook mock mode,
`MockModules.handle` runs ahead of core routes so out-of-tree `/api/sessions/*` and `/api/chats/*` mocks work.

### Dashboard extension points

Besides routes, tabs and action icons, a module's `defineModule` fills the dashboard's
slots (`frontend/src/modules/types.ts`). Core reads them only through
`frontend/src/modules/slots.ts`, on first use, from its **contributors**: each enabled
module, in `poseidonModules` order.

| Field | Where core renders it |
|---|---|
| `inbox: [{kind, key, order, label, colorVar, empty, itemKey?, href?, RowAction?}]` | An Inbox section per bucket the Go module registers through `h.Inbox()` (same `key`, `kind`, `order`; core's own sit at `15`, `25`, `50–80`, and core modules at `10`, `20`, `30`). `InboxPage` merges core's and the contributed ones by `order` and draws only those whose key the response carries (`Object.hasOwn`): a switched-off module sends none, a `null` bucket still shows its `empty` line. `itemKey` is the row key and its seen-tracking identity (default: the vessel); `href` the in-app link (default: the vessel's chat); `RowAction` wraps each row and calls `children(action?)` with `{onClick, pending, title, label?}`, so it can use its own mutation hook. |
| `sessionOverlays: {<field>: {needsYou?(value, session), ChatCard?}}` | Keyed by the field the Go overlay writes on `GET /api/sessions`. `needsYou` (lib/sessions) asks every overlay whose field is set; `ChatConversation` renders each `ChatCard` with `{value, session, sessionKey}` before the question and plan cards (show only what belongs to `sessionKey`, `''` for the vessel's own chat). Declare the field on `Session` by declaration merging (`declare module '../../api/types' { interface Session { … } }`) in the module's `types.ts`: relative, because `vite.config.ts` compiles the mock's imports without the `@/` alias. |
| `settings: [{section, id, title, blurb, Panel, useVisible?, layout?, sectionLabel?, sectionIcon?, sectionGroup?}]` | A block in `/settings/<section>`. `SETTINGS_SLOTS` (`pages/settingsSections.ts`) keeps core's rail and each section's block order by id: a core block lands at its slot, a module's last; a section core does not list goes last on the rail, or last under the `sectionGroup` heading (`Admin`), with `sectionLabel`/`sectionIcon`; a section left without blocks is dropped. `useVisible` is a hook Settings calls for every block on every render. `layout` makes it one layout's option, shown under the layout picker only while that layout is drawn. |
| `ShellOverlay`, `BrandBadge`, `AfterBrand` | Components: mounted once beside whichever layout renders (`LayoutHost`); inside the rail's brand link; atop the layout's chat column (Tide's). |
| `navTabs[].RailEntry` | Optional wrapper component (`{compact, children}`, via `railEntrySlot` in `modules/slots`) that wraps a solo rail entry in `NavRail` (`compact={false}` in Tide, `compact={true}` in Minimal) instead of `NavGroupMenu` (used by a module for an attention hover card). |
| `ComposerAccessory` | A component with `{chat, session, sessionKey, running, onPick}` above a conversation's composer; `onPick(text)` sends text as the next message (reply suggestions, say). |
| `mergeBox` | A component with `{repo, number, state}` (`open` · `merged` · `closed`) a module adds to a pull request's view (its deploy status, say). `mergeBoxSlot` lists the contributions for whichever module draws that view; core draws none, so it renders none itself. |
| `DraftTool` | A component with `{draft, setDraft, disabled}` (`draftToolSlot` in `modules/slots`) after the attach button of both the new-chat and the conversation composer: it writes into the unsent draft, which the person still edits and sends (dictation, say). |
| `ChatHeaderItem`, `ChatCard`, `ChatDrawerSection`, `ComposerTool` | Components with `{chat, session, sessionKey, gone}` (`chatSlot` in `modules/slots`): beside a layout's conversation header crumb (Tide's), after the transcript above the live activity line, in the context drawer below its pull requests, and in the composer's toolbar after its attach button and draft tools (a chat channel's thread link and detach toggle). Show only what belongs to `sessionKey`; `gone` (`deleted` or `reaped`) means the host is gone and `session` unset. |
| `ChatOverlay` | A component with the same props, first inside the conversation (`data-part="conversation"`), for an effect over it; its CSS may move the transcript (`data-part="transcript"`). |
| `wording: {<line id>: text}` | Rewords lines of core's plain dashboard copy, keyed as `PLAIN` in `lib/wording.ts` (a phase, the Inbox's name, a gone vessel's notice); a templated line is a function of the same arguments. Core reads each line through `word(id)` at render, and the first contributor that sets a line wins. A line id is permanent. |
| `paletteActions: [{id, label, Icon, command, hidden?}]` | Actions in the command palette that run a key command (`runCommand`), usually one of the module's own `keymaps` commands; a `hidden` one shows only for a query of three or more letters found in its label. |
| `chatSources: [{source, label, Icon?, readOnlyPlaceholder?}]` | A chat source the module owns, by `chats.source` (`chatSource` in `modules/slots`): `label` in the conversation header's eyebrow, `Icon` as the compact chat list's mark for an idle row, `readOnlyPlaceholder` in the composer while the dashboard cannot send into it. Core names only its own `vcs` and `cli`. |
| `useGoneChatAction` | A hook given those props that returns the label of what the module offers a gone chat (`'Restore chat'`), or `undefined`; core's gone notice and composer hint then name it instead of a new chat. Called on every render inside `ChatSlotHooksBridge`. |
| `stageTabs: [{id, label, Icon, shows \| useShows, Badge?, Body, beside?}]` | A view on a conversation's stage between Chat and Terminal (in registry order), switched from its header (`StageTabs`); the `github` module's Changes. `id` is the `?view=` value links carry, so it is permanent; `shows({chat, session, sessionKey})` is a pure check, or `useShows` the same as a hook when the answer takes a read (core calls it in `ChatSlotHooksBridge`, so the tab appears once it answers); a link to a view that doesn't show opens Chat. `Body` fills the stage and stays mounted once opened; a docked side pane has no stage. With `beside`, Body also shows next to the transcript while Chat is the view, docked as a column or floating over it (the reader's choice, `lib/besideChat`; floating where the column would leave the transcript under 400px); a module's live preview pane can. A component reaches the stage through `useStageControls()` (`lib/stage`), null where there is none: `open(view, params)` switches it, `send(text)` queues the reader's next message in the chat (absent where it can take none). A surface that does more with a mermaid diagram than draw it renders every fence under it through `MermaidRendererContext` (`lib/mermaid`); the Changes view uses it to pin comments to a flowchart's boxes and arrows. |
| `themes: [{id, label, swatch, scheme}]` | Settings › Look › Theme, after core's; the module's CSS holds each `[data-theme="<id>"]` block. The CSS contract: `docs/design/themes-and-layouts.md`. |
| `layouts: [{id, label, description, Component}]` | Settings › Look › Dashboard layout, after core's Tide and Minimal; the chosen one renders under the router (`LayoutHost`). |
| `boot()` | Runs once before the first paint (`main.tsx`), only for contributors enabled here. |
| `featureQueries: QueryKey[]` | Query keys that list features. `featuresChanged(qc)` (`modules/slots`) refreshes `qk.sessions` and every contributor's; call it after creating, promoting or starting a feature instead of naming another module's keys. |
| `agents: {harnesses, providers, useAvailability}` | The model picker and every surface that names an agent (`lib/agentCatalog`; `lib/providers` reads it): a `HarnessEntry` is a rail row (`id` = `spec.harness`, `order` — Claude Code is 0, `defaultModel`, `launchDefault`, `tint`, `Glyph`, `caps` — fork, rewind and the composer's slash commands), a `ProviderEntry` a tab under each harness it lists (`owns(model)` claims ids, `vesselProvider` is what a create call sends, `groups(harness, catalog)`, an optional `useCatalog(enabled)` hook for a fetched list, `shortLabel`). `useAvailability` runs inside an isolated per-module adapter in `ModuleHooksProvider`, answering per harness and provider id; an id it leaves out is available. A switched-off module's harnesses and models are hidden, a pin or favorite on them falls back, and a running chat on one renders with its raw id and a neutral mark. A harness the gateway serves (the runtime config's `harnesses`) that no dashboard module contributes still gets a plain rail row, named by its id, so a gateway compiling in an out-of-tree harness launches it from core's dashboard. |
| `credentials: [{id, order, Slot, errors?, kind?, tabLabel?, useAttention?, callbackParam?}]` | A slot in Settings → Credentials and the 428 credential dialog: an `agent` one (the default) between the `claude` module's (0) and GitHub (100) on the Agents tab, an `account` one after GitHub, on a tab of its own whose id is the slot's (a `?tab=` URL) and label `tabLabel`. `useAttention` runs inside an isolated per-slot adapter in `CredentialsPanel` and marks its tab as needing the reader; `callbackParam` is the query parameter its OAuth callback lands on `/settings` with (`?<param>=connected`), which opens that tab. A create refused with `428` and one of its `errors` codes opens the dialog on it (`credentialSlotFor`); the `Slot` frame is `CredentialsPanel`'s `Slot`. |
| `capabilityRenderers: [{id, match, Chips, Grant?}]` | A write run's capabilities the module's `match` takes: `Chips` in `CapabilityChips` (runs list and approval card), `Grant` on the approval card with `{capabilities, authorEmail, runId, sha256, accessGrants}`. A `Grant` that fetches a stored artifact by `runId` must bind the artifact's digest into a grant's hashed `spec` and check it before showing it: `runId` alone does not prove the shown artifact is the approved one. |
| `markdownLinks: [{match, Link}]` | Chat markdown (`components/Markdown.tsx`): an external link the first contributor's `match(href)` takes renders as `<Link href label />` (the `github` module's live PR badge); with none it stays a plain link. |
| `sidebarRenderers: {[name]: Component}` | The sidebar's chat list (`ChatList`): draws a server section whose rules say `render <name>` (the platform's Pinned). It gets `{section, chats, layout, renderRow(chat, drop?), open, toggle, dragId, endDrag, query, showMore?}`: `layout` is every chat the renderer lays out however the section pages or narrows, or `'unavailable'` when the module's read failed (write nothing then). Folds go through `useSidebarFold(key, defaultOpen)` (`lib/sidebarFold`), the one fold store. |
| `useChatRowActions`, `useBulkChatActions`, `useChatPatch` | Hooks the chat list calls on every render. Row actions `(chat, {top, now}) => RowAction[]` sit after Mark as done in the menu, the hover buttons (an `Icon`), a swipe and the `.` palette, all found by action id; bulk actions `{id, label, Icon, run(chats)}` are buttons on the selection bar; a patch `(chat) => chat` shows a change inside its undo window before the server has it. |
| `chatTouched`, `chatCountdown` | `chatTouched(chat, now)` is a later time than its last message that the chat moved for the reader (a snooze's wake), for sort and age; `chatCountdown(chat, now)` is a time ahead the row counts down to instead, with its tooltip. |
| `keymaps: [{id, label, commands?, bindings, active?, offHint?}]` | Keys for the one dashboard listener (`lib/keymap`) and the `?` shortcut sheet. A binding names a core command (`messages.first`, `stage.next`, …) or one of the keymap's own `commands`, optionally only inside a `data-keyscope`, with an `arg` for its handler and a `label` of its own (the `github` module's `g f` opens its Changes tab through core's `stage.open`); whatever mounted component calls `useKeyCommand(id, run)` handles it, the last mounted first. `active()` is read on every key press. `lib/keymap.test.tsx` fails when two bindings share keys, or one is a prefix of another, across core and every compiled-in module. |

Also for modules: `useModuleEnabled(id)` (`modules/slots`) is true while module `id` is
enabled here; `components/shared/` holds the pickers several features share (`ReassignPicker` takes
`onReassignItem` for a card with no vessel). `navGroups: [{id, label, icon, mobileLanding?}]`
declares rail groups after core's Chat and Inbox that any module's `navTabs` join by `group`; one
with `mobileLanding` gets a phone bar entry on the first of those pages the deployment has (else its
first page), and a vim `g <key>` binding to `goto.group` with the group id as `arg` jumps to it. A
switched-off module's page keeps its group's sub-tabs (`navGroupAt`). On a page the Vite dev server serves
(`npm run dev`, `npm run dev:mock`, Storybook; `runtimeConfigPlugin` in `mock/server.ts`),
`?modules=a,b` replaces that list (`?modules=` for none), so Playwright can render modules off.

`modules/slotsLoad.test.ts` fails when the slots read `api/hooks` before it is set, which
`api/hooks` → `lib/sessions` → `modules/slots` would otherwise allow.

## Boundaries, enforced in CI

`pkg/moduletree` holds these checks; `gateway/modules/modules_test.go` and `schema_test.go` run them on core's tree
and a deployment's own tree test on its modules (its modules directory and list, its own `boundaries.todo`, `.env.example`
and Vite config). They fail the build when (test files included):

- anything outside `gateway/modules` imports a module, except `gateway/cmd` (the main) importing `gateway/modules/all`, which `gateway/server`'s and `gateway/integrationtest`'s tests (mounting `all.Core()`) may also import;
- a module imports another module (no `boundaries.todo` line excuses that), or any package of this repository's Go module other than `pkg/...`, `api/v1alpha1` (the operator's generated CRD types, a contract modules may import like `pkg/`) and itself — unless the exact edge (`<module package> -> <imported package>`, repo-relative) is listed in `gateway/modules/boundaries.todo`. A listed edge that no longer exists fails, and so does a line count other than `moduletree.Tree.TodoEdges` (default `0`; `gateway/modules/boundaries.todo` is empty in core), so a new edge shows up in review as a raised constant;
- core SQL — a string literal in a non-test Go file or a `.sql` file outside core migrations — names a core module's table after `FROM`, `JOIN`, `INTO`, `UPDATE`, `TABLE` or `REFERENCES` (sqlc sees only query files, and the role's `search_path` would keep such a read working with the module off); on a booted database, a foreign key or a view points into a module schema from outside it;
- a module's SQL (its `.sql` files and non-test Go string literals) names a core table after `FROM`, `JOIN`, `USING`, `INTO`, `UPDATE`, `TABLE` or `TRUNCATE` (or later in a comma list there), or as `public.<table>` anywhere, unless `boundaries.todo` lists `<module> -> sql:public.<table>` (`TestModuleTree`, `pkg/moduletree`), and a listed table it no longer names fails too; a foreign key into core needs no line;
- a module directory is missing from `gateway/modules/all` (its name must be the manifest ID), from `helm/poseidon/values.yaml` `modules:` (as `enabled: false`, or unset `enabled` for a module `modules.preset` names, plus any module-owned settings), from `.env.example`'s `POSEIDON_MODULES_ENABLED`, or from CODEOWNERS with its manifest owners plus the platform owner (`Tree.PlatformOwner`, when the tree sets one) — for its Go and frontend directories and every platform skill that calls one of its `/agent` prefixes — below `*`, with no later, broader rule (`/gateway/`, `*.go`) taking its files back and no later rule taking some of them (`/gateway/modules/*/migrations/`) without those owners;
- a compiled-in module fails to provision on `moduletest`, or one of its migrations creates its schema or holds a statement that cannot run in one transaction;
- a frontend module id has no Go module, or its directory is missing from `poseidonModules` in `frontend/vite.config.ts`.

A module compiled in from another repo (its package is outside `gateway/modules/`)
needs no directory or CODEOWNERS line here, only its Helm key.

`frontend/src/modules/boundaries.test.ts` fails when core imports a module directory
(`src/modules/<id>/`) other than through `registry.ts`, when one module imports another,
the registry, `core.ts` or `routes.tsx` (which loads the registry), when `mock/` or `.storybook/` take
anything of a module but its `types.ts` and `mock.ts`, when a `types.ts` imports anything, or when a
`mock.ts` imports anything but `./types`; a
`vi.mock` path counts as an import. The framework files in `src/modules/` (`registry.ts`, `types.ts`,
`routes.tsx`, `slots.ts`) are core's to import; `core.ts`, the core preset list, only a Vite config reads. CI's DB job runs `hack/dbtests.sh`: every
package whose tests name `POSEIDON_TEST_DATABASE_URL` or open the database through
`dbtest.OpenDB`, `moduletest.Database`/`Migrate`, `moduletree.CheckDatabase`, or `servertest.OpenCore`
runs on its own cloned database from a single core-migrated template, so a module's DB tests run
without a list to update; a package of a nested deployment module runs from there.

## Ownership

CODEOWNERS gives each module's paths to its owners **plus `@LucStr`**, so a
single-owner module can still get a second approval. The contract, the registry
lists, `boundaries.todo` and core stay with the platform owner.

An owner merges inside their module alone, and nobody merges into someone else's area without
one of its owners. GitHub's "Require review from Code Owners" cannot say the first half (it
never counts the author's own ownership, and an Actions bot cannot be a code owner), so a
deployment repo wires one status check, **`Code owners`**, around the reusable script
`.github/scripts/code-owners.cjs` (core wires it on its own `main` too, in `.github/workflows/code-owners.yml`,
reading the logins it trusts from repo variables). Where wired, it fails
until every changed path (both sides of a rename)
is either owned by the PR's author, while every commit on it is the author's or
the deployment's bot account's, or approved by one of that path's owners; and no reviewer's standing review
requests changes. A Renovate PR that Renovate will automerge, carrying only Renovate's verified
API commits, passes without review, and so does an upstream-bump PR from `CODE_OWNERS_BUMP_BOT` on
`CODE_OWNERS_BUMP_BRANCH` that touches only `CODE_OWNERS_BUMP_FILES`. Two people who own none of a path cannot clear it between
them, and a `github-actions[bot]` approval clears nothing. An approval a module submits on
someone's behalf counts like their own review, so it clears just the paths that person owns. Listing someone in CODEOWNERS therefore grants them merge on
those paths in repos enforcing the check. A team owner never matches: the workflow's token cannot read
team membership.

Where enforced, the check runs on `pull_request_target`, so it executes `main`'s copy of the script against
`main`'s CODEOWNERS, never the PR's. That event never fires on a review, so a companion rerun
workflow re-runs the head commit's run on every submitted, edited or dismissed
review. An approval holds across later pushes, as on GitHub with
stale-approval dismissal off.

The check is a process gate, not a security boundary against people with write access: branch
protection matches it by name, and any workflow on any branch can post a passing status of that
name onto a PR's head commit. Making it unforgeable takes a check posted by a dedicated GitHub App
and pinned to it in branch protection, which this repo chose not to run.

## Out-of-tree modules

Two steps, in this order:

1. **Compiled in from another repo.** `pkg/moduleapi` is outside `internal/`, so a
   Go module in another repo can implement `Module` and test against
   `pkg/moduleapi/moduletest`; a deployment lists it in `poseidon.yaml` (Building a deployment, below) and its
   values set `modules.<id>.enabled: true`. A module that already
   has no `boundaries.todo` entries is ready for this today.
   The dashboard half is the `@poseidon/dashboard` package (`frontend/`, `npm run build:package`); a module's UI
   imports it through `@poseidon/dashboard/sdk` (docs/design/contracts.md):
   a deployment's Vite config passes `@poseidon/dashboard/modules/core` and its own module
   directories to `poseidonModules` (`@poseidon/dashboard/vite`) or `buildDashboardConfig`
   (`@poseidon/dashboard/vite-config`). When the host app defines no `@` alias of its own,
   `poseidonModules` points `@/` at the dashboard's source; when the host defines its own `@` alias
   (a host regex alias for `@/` should contain a literal `@/`), `@/` resolves to the dashboard's
   source only for dashboard package files and out-of-tree modules, leaving the host's own `@/` intact.
   Its deploy config is a chart of its own, rendered beside core's from the same values file (ADR 0004). It
   declares only its own `modules.<id>` blocks: core's keys it reads (`global.namespace`, `gateway.port`,
   `ingress.envoy.*`, `secrets.*`…) come from poseidon-build's generated values, so it gives them no defaults and
   uses `required` for the ones it cannot work without. An image it renders takes core's one tag fallback, never
   `latest`. The deployment's release job packages the chart with `--app-version` set to the release, so
   `.Chart.AppVersion` is that release. Take `poseidon.ownImageTag` and core's other shared helpers
   from `hack/gen-module-schema -helpers`: an image's own tag, else `global.imageTag`, else `.Chart.AppVersion`, an explicit `0` kept.
   Core's chart and the module charts move to a release together, as `global.requireChartTag` demands: a core chart from before
   `modules.settings` refuses values that carry it.
2. **A separate service** (future): the same
   `Manifest` plus `kind: remote` and a service URL in Helm values. The gateway
   proxies the declared prefixes behind the same per-surface auth, replaces
   `Cookie`/`Authorization` with a short-lived signed assertion carrying the
   `Viewer` claims, delivers events as Standard Webhooks, and renders full pages
   in a sandboxed iframe on a separate registrable domain (Poseidon's cookies are
   host-only, but other services' parent-domain cookies would reach it). This is
   Argo CD proxy extensions plus Atlassian Connect, with signed identity instead
   of trusted headers.

## Building a deployment

A deployment never writes its own `main.go`, Vite config or image build. It names its modules in `poseidon.yaml`
and `poseidon-build` (`cmd/poseidon-build`, a Go module of its own so its registry client stays out of core's
requirements) generates the rest, as `xcaddy` does for Caddy (docs/adr/0006).

```yaml
# poseidon.yaml
core:
  version: v0.1.102                   # the release; it pins the builder too
  commit: 4f1c…                       # what the version resolved to; `update` and Renovate write it
registry: ghcr.io/acme/poseidon       # every image lands here under one tag; ending in "-", a name prefix
mirrors: []                           # copies of every image by digest, e.g. [ghcr.io/acme/poseidon-]
tag: release                          # publish -tag names it (a git tag on HEAD); hash (default): b-<hash of this file>
values: deploy/poseidon.values.yaml   # the generated values, inside the GitOps tree; the dashboard lockfile sits beside it
sources:
  - git: https://github.com/acme/poseidon-modules
    ref: v1.4.0                       # a tag, branch or full commit
    commit: 9b2e…                     # keep it right after ref, so one Renovate rule bumps both
    path: ""                          # the Go module's directory in the repository, when not the root
    modules: [weather, radar]         # required; [] makes the source a Go dependency only
  - local: .                          # this repository's own Go module beside poseidon.yaml; needs tag: release
    modules: [billing]
```

A source is any repository laid out as above: `modules/<id>/` exporting `func New() moduleapi.Module`, with
optional `web/index.tsx`, `image/Dockerfile` (built with the Go module root as context; every
`COPY --from=go /<dir>/<bin>` is a `./cmd/<bin>` the build compiles and hands in), `image/packs/`, `operator/`
(`func New() harness.Harness`, for a module whose manifest declares one harness),
`controllers/` (`func Setup(ctrl.Manager) error`), `api/v1alpha1/` (gateway `AddToScheme`),
`packs/modules/<id>/`, `bin/<name>/` (a program built into the gateway image as `/<id>-<name>`, e.g. for its
`init.command`), `hooks.yaml` (below), a `helm/module-settings.yaml` (see Settings), a `helm/core-keys.yaml` listing core's
values its chart reads, a `sidebar/org.rules` at the root (at most one source: the org's sidebar
layer), and an `index.ts` exporting `ORDER`, the dashboard order its modules want, and `AFTER: [id, anchor][]`,
each moving a module right after another. A module with `Manifest.Vessel` and no `image/Dockerfile` gets an
image of just its `packs/modules/<id>/` (`module.json` with `packs`). A local source's image builds from a
context of only `modules/<id>/` and `packs/modules/<id>/`, and its `compose/` package may export
`Gateway(*server.Options)`, which the generated gateway and the probe call after the generated options: it may
replace a module under its id (a module built with options, one instance shared with another's hook) and add
KubeTypes, never change the module set or set `Web`. A local source's `go.mod` must require core and every source
at exactly `poseidon.yaml`'s versions.

| Command | Credentials | Does |
|---|---|---|
| `update` | git read, npm read with `-npm` (only for its git, `go get` and npm commands) | moves core and the sources to the releases asked for (`-core v…`, `-source <url>=v…`; without either, re-pins the current ones) in `poseidon.yaml`, a local source's `go.mod`, the org image (`-org-image`) and a `package.json` (`-npm <dir>`), then writes the dashboard lockfile and the values file |
| `fetch` | git read | refuses a tag that moved off its pinned commit, then clones core and every git source; runs no source code |
| `build` | none | refuses stale values or lockfile (`-write-values` writes the candidate values and `out/stale` and stops), then builds the dashboard, gateway, operator, packs and each module image into `out/` |
| `lock` | none | resolves the dashboard lockfile from the sources without install scripts and refuses one that fetches from anywhere but registry.npmjs.org |
| `adopt-values` | none | copies build's regenerated values into the deployment after checking they name only this build's images and carry exactly the sources' `hooks.yaml`, `helm/module-settings.yaml` and sidebar rules, read again from the sources |
| `publish` | push, and read when core's images sit in a private registry | pushes what build made under the build's tag (only on a 404, gateway last), copies each image to the mirrors by digest; runs no source code |

`update` runs `go get` and `go mod tidy` first and writes the versions Go settles on everywhere else; it fails when they are
not the ones asked for, and a failure leaves every file as it was. In `poseidon.yaml` it changes only version, ref and commit lines. Its probe is the one step that
runs a module's code: it gets an environment of its own, without tokens, git config or `.npmrc`. `-pins` stops before it, so
a job holding a write token can write the same pins and lockfiles and take the values from a job that holds none
(`adopt-values`). `-bare` writes only the versions, refs and commits in `poseidon.yaml` and the org image's release, even when they do not
go together: it touches no `go.mod`, lockfile or values, so a bump whose generation fails can still open a pull request.

Module images build with `docker buildx` to an OCI layout, which needs a `docker-container` builder (`docker buildx
create --use` locally; the reusable workflow's `setup-buildx-action` makes one).

- **The probe.** `update` and `build` generate a program that compiles every selected module with core's and
  prints each manifest's id, `Requires`, `Vessel` and harnesses. It runs `server.CheckModules` (what the gateway
  refuses at boot) and `harness.Install` over `operator/all`'s adapters plus the selected ones. The build fails on
  that, on an id that differs from its directory, a vessel part with neither an image nor packs, an image without
  a vessel part, a harness without an adapter (or an adapter driving another), and a source requiring a newer
  core or source than the build has. `-values <file>` also fails an enabled id no source compiles in, or one whose
  `Requires` is off; `-org-image <Dockerfile>` fails an org image whose `poseidon-os` base is another core release.
- **What it generates.** A Go module requiring and replacing core and every source with its clone (Go needs no
  private-module access), the gateway (`all.Compiled()` plus the selected `New()`s), an operator only when a selected
  module has `operator/` or `controllers/` (`operator/all.Options()` plus adapters and controllers; otherwise the values name core's operator),
  and the dashboard: one npm workspace of core's `frontend/` and each source's packed `package.json` files
  (`name`, `exports["./modules/*"]`, `files`, runtime `dependencies`), entries `./src/modules/<id>` and
  `<name>/modules/<id>`, ordered by each source's `ORDER`, then core's, then the rest, then each `AFTER`. A
  dependency on core's or a source's package (an `npm:` alias at that source's version included) resolves to the
  workspace package; every other one must be a registry version, and `poseidon.dashboard-lock.json` pins them.
- **What it pushes.** `<registry>/gateway` and `/operator` (distroless plus the binary; the gateway also carries
  core's packs and the selected modules'), `/platform` (core's, plus one layer with the packs of selected modules
  that have no vessel part), and `/module-<id>` for every module with a vessel part: core's copied, the others
  built once to an OCI layout, linted with `poseidon-init lint-module` on the tree extracted from that layout, and
  pushed. A module image is also tagged `in-<hash of its source commit, path, id and core>`; a later build whose
  inputs match copies that image instead of pushing its own, so bumping another source leaves a module's digest
  alone and nodes pull nothing new. Module images also build with `SOURCE_DATE_EPOCH` at their source's commit
  time and rewritten timestamps, so a rebuild differs only where the module's own Dockerfile is not reproducible. All share one tag, a hash of the
  normalised `poseidon.yaml`, so a module still never runs beside another release's platform. Images are
  linux/amd64 only, as core's are.
- **The values file** sets `modules.compiled` (core's chart default plus every selected id; core's chart fails a
  `modules.<id>` it does not list), `modules.requires` (each module's `Manifest.Requires`; the chart fails an enabled
  module whose requirement is off), the core keys sibling charts read (each source's `helm/core-keys.yaml`, a list of paths,
  with core's chart defaults, so a sibling chart declares none of them and the deployment's values still win),
  `global.imageTag`, `images.{gateway,operator,platform,modules}`,
  `modules.<id>.vesselImage`/`vesselExposures` for each selected module with a vessel part (core's chart carries
  core's), `modules.settings` from each source's `helm/module-settings.yaml` (the build fails when the compiled manifests
  disagree with it), `modules.<id>.hooksTemplate` from each selected module's `hooks.yaml` and `gateway.sidebar.orgRules`.
  A sibling chart copies core's `templates/_shared.tpl` with `hack/gen-module-schema -helpers` (`Tree.ChartHelpers` checks the copy).
  `hooks.yaml` is a Helm template of the module's hooks; core's chart renders it with `.Module` (its block) and
  `.Values`, checks the result against the hook schema (`templates/_hookschema.tpl`, generated by
  `hack/gen-module-schema -helm`) and fails a key also written by hand, except the env lists and `externalExactPaths`, which merge. In release mode the values name no
  tags and set `global.requireChartTag`: the deployment pins the release tag, and the chart re-versioned at that tag
  refuses a gateway, operator or platform tag of another release. The deployment lists it before its own values, which keep `enabled`, env and secrets, and the org image
  (`images.vessel`): the builder does not build it, so keep its `poseidon-os` base on `core.version` and pass
  `-org-image`.
- **What the chart refuses.** One variable with two values in the env of a gateway, init or operator container (`gateway.extraEnv`, the modules' settings and hooks)
  or in the vessels' (`vessel.extraEnv`, `modules.<id>.vessel.env`), of which Kubernetes would keep the last, and any second entry for one the chart sets itself; and any key
  of an `env` or `envFrom` entry that Kubernetes does not know.
- **Renovate.** One regex manager bumps every version and its commit together (git tags as the datasource):

  ```json
  {
    "customManagers": [{
      "customType": "regex",
      "managerFilePatterns": ["/(^|/)poseidon\\.yaml$/"],
      "matchStrings": [
        "git: (?<packageName>https://\\S+)\\s+ref: (?<currentValue>v\\S+)\\s+commit: (?<currentDigest>[0-9a-f]{40})",
        "core:\\s+version: (?<currentValue>v\\S+)\\s+commit: (?<currentDigest>[0-9a-f]{40})"
      ],
      "datasourceTemplate": "git-tags",
      "packageNameTemplate": "{{#if packageName}}{{{packageName}}}{{else}}https://github.com/RapidataAI/poseidon-core{{/if}}"
    }]
  }
  ```

  A bump changes the tag, so the values file goes stale. With `refresh: true` and an `app-id` (or a
  `refresh_token` that can push to the pull request's branch), the workflow's `refresh` job adopts build's values,
  resolves the lockfile itself and commits both (through the API, verified, with an app), and CI runs again; the
  stale head's run fails, so only the refreshed head can go green and merge; group the core bump with the org image's `poseidon-os` bump so both land together.
- **Trust.** A source's code runs in the gateway, the operator, the dashboard and the build job. The
  reusable workflow (`.github/workflows/poseidon-build.yml`) runs fetch, build, refresh and publish as separate
  jobs: only fetch holds the git token, build none, and only publish (behind an approved environment) the push
  credentials and OIDC; fetch and publish download the builder from core's release (or build it from core's
  source) rather than trusting an artifact.
  A caller whose publish waits for other jobs calls it twice in one run: once to build, once with `prebuilt` to publish.
  With `gcp-registry`, publish logs in to that Artifact Registry host through Workload Identity Federation and
  refuses a registry or mirror on any host but it and ghcr.io; with `app-id`, each job mints its own token.
- **Adding and removing.** An ordinary module is added and enabled in one change. A harness module is enabled
  in a later one, once the new operator leads and the gateway that has it on holds the worker lease. Removing a
  module: switch it off, wait until every vessel that carried it has woken or been retired, then drop it.

## Adding a module

Follow `.claude/skills/add-module/SKILL.md`; `modules_test.go` fails until every
hook-up (registry, Helm, `.env.example`, CODEOWNERS) is in place. It then runs nowhere until each
deployment's values switch it on.

### Deployment integrations

An enabled module may pass Kubernetes lists under `modules.<id>`. The gateway
consumes `env`, `envFrom`, `volumes` and `volumeMounts`. The operator consumes
`operator.env`, `operator.envFrom` and appends `vessel.env` to vessel defaults. Both receive
`connectors` in the same format as `vessel.connectors`. The external ingress takes `externalExactPaths` for exact callbacks alongside `externalPaths` for prefixes. Keep names unique across
modules. The module chart owns the referenced objects.
Use `sessionExtraEgress` for additional NetworkPolicy egress rules with explicit
destinations on unprofiled and web-enabled session pods. It never changes restricted profiles.

A selected source can ship `modules/<id>/controllers` exporting `Setup(ctrl.Manager) error`.
The generated operator appends it to `run.Options.Controllers` once. Setup runs before
manager startup. Return early when the module's enabled-only operator configuration
is absent. The generator adds `api/v1alpha1.AddToScheme` to gateway `KubeTypes` for
each selected module with that package. For modules with controllers it also adds
the registrar to `run.Options.KubeTypes` before manager creation. Hand-written
entrypoints must supply each registrar once per binary. Setup reuses the manager scheme.

A browser integration declares literal paths in `Manifest.CrossOriginPOST`
and registers each matching dashboard POST. Only a successfully mounted handler
gets the exception. It must validate Origin and content type itself. Session
authentication, maintenance and access checks still apply. Channels may supply
`DashboardConflict() (code, message string)` for the HTTP 409 response. The
default uses the source and module title. The dashboard resolves linked account
kinds through `accountLabels`, then the title of a module with that id.
