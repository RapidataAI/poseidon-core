# Packs, secrets, MCP and memory

What a vessel's workspace is assembled from: the packs its snapshot pins, the layered secrets, the MCP servers, and team/personal memory. Read before touching `pkg/packs`, `cmd/poseidon-init`, `gateway/internal/{packs,secrets}`, the `mcp` module (`gateway/modules/mcp`) or the memory hooks.

## A vessel's workspace is assembled from the packs its snapshot pins

- **A vessel's workspace is assembled from the packs its snapshot pins.**
  In git, `packs/` holds `platform/` and `modules/<id>/`; org (`orgs/<o>`) and personal
  (`users/<u>`) packs live in the Postgres pack store (Settings › What sessions get) and are
  laid out in the same layered structure when resolved at boot — each with `skills/`, `rules/`
  (one always-loaded `rules.md` plus `paths:`-scoped files) and a `settings.json` limited to the
  keys its layer owns. At spawn the gateway resolves `spec.snapshot` once
  (`gateway/internal/packs.Resolver`: org + the owner's personal pack, one
  REPEATABLE READ tx; a spawned child resolves its own, so it never runs a new platform image on its parent's
  older org skills; `POSEIDON_PACKS_RESOLVE=false` leaves it empty =
  every image pack). `poseidon-init boot` reads it from `GET /agent/snapshot`
  (cached on the PVC), then fetches **one bundle**, `GET /agent/packs`: the org and user packs that
  snapshot pins, laid out as a packs root without the copies another of them shadows, and for a profiled
  vessel each cut to its profile (`packs.Bundle`) — decided by the vessel's token alone, never in the pod.
  Init verifies its tree hash against the snapshot's `bundle`, adds the platform pack from its own image
  (the image the vessel pinned; the gateway's copy can be newer, so only init resolves a collision with it),
  symlinks skills into `workspace/skills/` and writes the always-on rules plus the skill list into `AGENTS.md`, unless
  the harness renders its own context (`rendersContext`, `docs/design/harness-contract.md`). Claude Code's
  `render-settings` **copies** rules to `.claude/rules/<n>-<scope>-<name>.md` (n = layer, so listings follow
  precedence) and links the listed skills into `.claude/skills/`, which Claude Code lists to the model and runs as
  `/<name>`. Elsewhere the skill list is rendered from every pinned skill's frontmatter (`description:` under its pack's
  heading, packs in layer order; `packs.RenderSkillList`). `listed: false` installs a skill in neither. A feature module's skills and rules live in
  `packs/modules/<id>/` and `LoadAll` folds them into the platform pack tagged with the module (docs/adr/0002); one whose
  module is off, or whose `requires:` names a feature that is off, is not installed at all (`packs.Gate`): features are the gateway's enabled module ids, sent on the
  snapshot, and `exposures`, which init adds when the pod has public URLs; a
  snapshot without `features` (an older gateway, or local compose) gates nothing. Frontmatter and `pack.yaml` are YAML
  (`packs.ParseFrontmatter`; a block YAML refuses is read one `key: value` line at a time), and lint warns on a key nothing
  reads. An org or user rule's
  `replaces:` drops the named rules of less specific packs, so an org rewords a platform section for its
  deployment (an org's `platform-*` rules can carry its toolchain, clusters, API tokens and dump wording). The gateway's catalog drops the
  same files at start (`Catalog.SetFeatures`), so Settings, its file reads and the slash list never see them. A pack's rules carry no
  catalog: a publish strips the old generated block and `packs.Load` ignores it — Claude Code ignores symlinked rule files
  and rule dirs, and `paths:` globs match only real paths under the cwd, never the
  `/home/agent/workspace` symlink. The org pack is required: no snapshot and no
  cache, or no bundle (the gateway serves none while a required pack has no revision), and boot retries
  with backoff and the agent never starts; a user pack without a revision is left out of the bundle
  and listed in its `bundle.json` as skipped. Collisions: user > org shadow, never a
  platform skill or one an org `locked:`. `go test ./pkg/packs` lints the repo's packs (caps, ownership,
  pointers to skills a vessel may not have). **There are no team packs.** Every team's skills and rules live in the org pack. **An org pack changes only by people who hold `core.manage-org-pack`**
  (`Store.CanPublish`); an agent acting for anyone else proposes the change instead (`CanPropose`, whatever
  it touches), which the Inbox of everyone holding `core.manage-org-pack` lists until one decides it, and the proposing chat is woken with
  the decision, so nobody has to chase an admin. Every change is a revision, and
  Settings › What sessions get reverts to an old one by republishing it. **Personal packs**: each person owns
  `user/<user id>` (`packs.UserPack`), the only one they can read or publish; the resolver pins it
  once it has a revision (no image copy to fall back on). Roles come from role bindings and
  `gateway.authz.admins` (docs/design/authz.md). `user_profiles` keys on `users(id)`. The caller's
  settings (`outputStyle`, `notifyTerminal`, `disableAutoCompact`, `autoCompactWindow`, `progressUpdates`) are pinned into `spec.snapshot.settings` at spawn;
  a local compose boot, which has no snapshot, keeps both on. The gateway image bakes `packs/` at `/packs` for that
  list and the chat drawer's Packs row. **Pack store** (`POSEIDON_PACKS_STORE`): immutable
  `pack_revisions`/`pack_files`/`pack_blobs`; a revision's `sha256` is `pkg/packs.Tree.Hash`
  over its files, so init verifies the extracted tree whatever the archive bytes. Spawns pin
  each pack's newest live rev (else rev 0 = image copy; revisions that cannot be read pin nothing, and the vessel pins at first boot), and a dashboard restart (Restart pod,
  Restart as) re-pins first; the session card's updates name what a restart brings, MCP servers
  included (`web.restartUpdates`: added or removed, a key set or, via the `mcp` module, an
  account connected after the pod started); the bundle is a gzip tar (zstd would break init's stdlib-only build),
  cached in `POSEIDON_PACKS_BUCKET` under the hash of the snapshot that pins it, and init keeps it sealed
  read-only under `$DATA_DIR/.poseidon/bundles/<tree hash>/`, so a warm vessel boots while the gateway is
  down. Org packs
  exist **only in the store** (`hack/check-packs-platform-only.sh` keeps them out
  of git): Settings › What sessions get edits them, and `POST /agent/packs/<scope>/<name>` publishes
  from a vessel, live at once, **unless the change touches a path in
  `gateway.packs.approvalPaths`** (Helm; default `mcp/` and `profiles/`, the files that decide what a session may reach): then the whole change
  is a `proposed` revision no session loads until the person the agent acts for approves it on the
  card in its chat or from the Inbox (`POST /api/packs/{pack}/revisions/{rev}/approve|reject`).
  Approving publishes the proposal's files on the newest live revision, or marks it `outdated` when
  one of them changed since (`Store.Decide`); either way the proposing chat is woken
  (`agentapi.PackDecisions`). `packs/platform` stays in git.
  An agent's pack and secret writes act for the vessel **owner** only (`agentapi.sessionOwner`): a chat
  someone else opened on the vessel, or a `sessionKey` the vessel never registered, is refused, never
  quietly run as the owner or as that chat's author. Every collaborator on a vessel (anyone who opened a
  chat on it, holds an editor share of one, or wrote in one: `VesselGranteeEmails`, the list `access.People`
  admits to its terminal) can drive its agent, and the agent picks its own `sessionKey` and writes its own
  transcript. So while the vessel has any grantee besides its owner, every secret write and personal-pack
  write is refused whatever the key or the turn, an admin's org-pack change becomes a proposal an admin
  decides, and `GET /agent/vessels` refuses to list the owner's other sessions.
  The vessel image bakes **only `packs/platform` and `packs/modules`**; org and user packs always arrive from the
  store, which the chart always runs together with the resolver. `/agent/snapshot` pins any unpinned
  vessel on the spot and answers 503 while it cannot, which the pod waits out; only a local compose
  boot (no gateway wiring) runs without a snapshot, from every pack on disk.

- **Settings shows the stack as it loads.** One page per layer (`lib/layers.ts`: You, the org,
  Poseidon) holds that pack's files, its secrets and, on You, memory. The profile row above them picks whose
  sessions the layers are seen as: Default (your chats) or a module's profile, whose page edits it and whose view
  of each layer (`lib/profileLens.ts`) is read-only.

## Secrets are env vars per layer, delivered as data

- **Secrets are env vars per layer, delivered as data.** `gateway/internal/secrets` keeps one
  Secret per subject in the gateway's namespace (`poseidon-env-org`, `-user-<hash>`;
  `POSEIDON_ORG_ENV_SECRET` names the org Secret the deployment's infrastructure provisions with ESO —
  every vendor key, read-only here, and the chart only references it; the operator also mounts it
  into every agent pod with an optional `envFrom`, so a Vessel on an older image or with retired
  refs still gets it) and resolves user > org for the vessel
  **owner**. `poseidon-init` writes `GET /agent/secrets` to `/run/poseidon/env` — a memory emptyDir,
  never the PVC, so secrets never persist on disk. Fresh every boot, never
  pinned. `BASH_ENV` sources it into every shell, so a value the agent sets (`poseidon-secret`, as the
  vessel owner, with their rights) reaches the next command; `poseidon-env-hook.sh` respawns the pane
  with `--continue` at the next idle Stop for MCP servers. `secrets.Reserved` keeps platform names out.
- **A write run carries the session's secrets, with optional run values on top.** `poseidon-run-env-org`
  and `poseidon-run-env-user-<hash>` (`Layer.Run`, `/api/secrets/run/{org|user}/{name}`) never reach
  `GET /agent/secrets`; at claim `Store.RunEnv` gives a run the owner's session env with each run value in
  its place, and `/agent/run/capabilities` lists those names. `secrets.ValidRunName` keeps proxy, CA,
  package-index and `KUBECONFIG` names out of a run: an approved run must mean what its reviewer read.

## MCP servers used sparingly, and always on a static bearer

- **MCP servers used sparingly, and always on a static bearer.** Built-in
  tools handle most work. A module's vessel image may ship one (the `browser` module's Playwright MCP,
  docs/adr/0005); a pack's server of the same id replaces it. **Each pack server is a file**, `mcp/<id>.yaml` (`pkg/mcpspec`):
  an org pack ships its own (a bug tracker's or analytics
  tool's http MCP, say) from the store, and a user pack adds or shadows one like a skill
  (never a platform one). `poseidon-init` hands the
  pinned set to the harness's `render-mcp` (Claude's writes `.mcp.json`); `${VAR}`
  stays literal except the boot-time `POSEIDON_GATEWAY_URL` (and a module's `${MODULE}`). Opt out with `POSEIDON_DISABLE_<ID>_MCP=1` (or the file's `optOut`). A token-authenticated server is only
  wired when its credential env var is present, so a missing secret degrades
  to "no server" rather than a broken boot.
  **A vessel never runs an OAuth flow** — it is headless — so an OAuth-only
  server is an `auth: oauth` file the gateway brokers (the `mcp` module, `gateway/modules/mcp`):
  Settings → MCP servers → Connect (`/api/connections/{id}/connect`) takes the grant in the
  browser, with endpoints from the file or discovered (RFC 9728 → 8414), one
  RFC 7591 registration cached per issuer and scope set (`oauth_clients`), or, where there is
  none (Slack, Google), an **org client** from `modules.mcp.oauthClients` — one app
  shared by everyone, keyed by its token endpoint's origin, which is the guard that
  its secret is only ever sent to that endpoint. The secret is gateway-only (chart
  ExternalSecret into the gateway namespace, like the GitHub App's), never
  `poseidon-org-env`, which every vessel mounts. A provider that refuses
  an internal hostname as a redirect host (Google) is sent
  `modules.mcp.oauthPublicRedirectURL` on every authorize/token call; the external
  ingress routes that one path on the public host to a handler that only
  302s to the internal callback, query untouched (`mcpgrant.PublicRoute`). A
  file's `oauth.authorizeParams` adds provider quirks to the authorize URL (Google's
  `access_type=offline`/`prompt=consent`, without which no refresh token comes back).
  How to add one: `packs/platform/skills/add-mcp-server/SKILL.md`.
  The rotating refresh token lives in a per-user Secret no CredentialRef names;
  the vessel's entry points at `/agent/mcp/<id>` on its bearer
  (`gateway/modules/mcp/proxy.go`), which reads the file from the vessel's *pinned* packs.
  Every URL a pack names is dialed through `pkg/safehttp`, public addresses
  only. The proxy forwards only for the vessel owner on a chat they authored,
  lists only the file's `tools.allow` prefixes, and DMs the owner whenever a
  call was prompted by someone else ("used" or "asked to change").
  **Writes are approval-gated, decided by the upstream's own annotations.** A
  `tools/call` is forwarded only when the `tools/list` the *gateway* fetched as the
  owner (`mcpgrant.ToolCache`, per server+owner, refetched on a miss) marks the tool
  `readOnlyHint: true`; any other listed tool is a write and a name it does not list is
  refused — fail closed, and never from the client's request, so a blind call to a
  hidden write cannot slip through. A grant is bound to the url (and any token endpoint the file
  names) it was made for (`mcpgrant.GrantBinding`); a pack file that later names another reads as
  not connected until its owner reconnects, so editing a pack cannot redirect anyone's tokens.
  A grant that was made but no longer serves (moved binding, no refresh token, refused renewal, whose time
  and words the store keeps in the grant) is an `oauthgrant.Lapse`: the empty server's instructions name
  it with the Settings URL, and Settings › MCP servers shows "needs reconnecting". A write the file's `tools.unheld` names exactly (a Gmail
  draft the owner still sends themselves) is forwarded like a read. Any other write is not forwarded: `mcpchanges` holds it in
  Postgres (`mcp.mcp_change_sets`/`_calls`, arguments verbatim) and answers
  with a JSON-RPC *result* naming the change set, so the agent ends its turn rather
  than retrying. Writes from the same chat join its pending set; one approval per set,
  bound to a sha256 over (server, tool, arguments) of every call in order, so a call
  that joins after the owner opened the card voids their approval. The one byte change
  after approval: a dump `publishRef` (an image a vessel staged with `/agent/dump?publish=true`)
  that is a whole JSON string at a Slides/Docs image-fetch field (`createImage.url`,
  `replaceImage.url|uri`, `replaceAllShapesWithImage.imageUrl`, `stretchedPictureFill.contentUrl`,
  `insertInlineImage.uri`) is spliced, at its exact byte offsets, into a sealed
  `https://<external host>/dump/_share?t=…` link that expires with the run (≤3 min), and the staged
  image is deleted after the call succeeds, or when the set is rejected, expires or is cut off. A
  publishRef anywhere else, or another person's, fails the set before anything is sent; the card
  shows what will be published, derived by the gateway (`mcp/publish.go`). A staged file of any type
  as the top-level `base64Content` of a Drive `create_file` is not sent as a link: the gateway
  uploads it to the Drive REST API on the owner's token (`mcp/drive.go`), since `/agent/mcp` caps a
  body at 1 MiB; an unheld `create_file` is uploaded the same way at once, not forwarded with the
  publishRef as its content. A Drive `download_file_content` whose response (the base64 twice, as text and
  structuredContent) would pass 12 MB, under the client's 16 MB cap, file or Google-native export, is
  answered the same way round: streamed into the owner's `_staged/` prefix, path and publishRef returned. Gmail's MCP
  server returns no attachment bytes, so the gateway lists and serves `get_attachment` itself (`mcp/gmail.go`):
  the REST attachment, on the owner's token, staged the same way. Only the account
  owner decides, on a card in the chat or from the Inbox. Approve is one guarded
  UPDATE (`pending → approved`) before anything is sent, so it executes at most once;
  the calls go out in order on the owner's token, stop at the first failure, and every
  outcome (applied, failed, rejected, a send cut off by a restart — never re-sent) is enqueued into the
  originating chat, waking a sleeping pod (a set undecided for 14 days lapses with only a note); the wake prompt clips each result, and
  the holding chat reads them whole at `GET /agent/mcp/changes/{id}`. The chat
  shows the outcome as an `mcp.*` action note (server, tools, decider; calls behind the
  owner-only GET), and the tailer drops the wake prompt's echo (the module's `mcp-change` relay).
  Before a decision, the holding chat may withdraw its own set (`/agent/mcp/changes/{id}/withdraw`):
  nothing is sent, the chat gets an `mcp.withdrawn` note and no wake, since the agent asked for it.
  With the `mcp` module off (`modules.mcp.enabled` not `true`) every other pack server still starts; an `auth: oauth`
  one answers `404 module_disabled`, and no change set can be held.
  Key-bearing servers write the literal
  `${VAR}` into `.mcp.json` and let the SDK expand it, so no credential lands on
  the PVC. `poseidon-init refresh` (re-pin + reassemble) and the Stop hook bring a
  just-published server into the running session.
  New MCP servers should clear a high bar: a real, recurring need that
  built-ins can't cover.

## Personal memory follows the person, not the PVC

- **Personal memory follows the person, not the PVC.** Claude Code's auto-memory is a
  directory on disk, so every new vessel used to start knowing nothing about its owner.
  `poseidon-init` points `autoMemoryDirectory` at one directory per vessel
  (`$DATA_DIR/.poseidon/memory`, shared by every project in it) and syncs it over
  `/agent/memory` at boot, detached from a Stop hook (`poseidon-memory-hook.sh`), and in the
  foreground from preStop (`poseidon-checkpoint.sh`, `--wait`) — so a session deleted while
  asleep never takes unsynced memory with it. The store is the owner's **`memory/<user id>`
  pack**: every sync that changes something is one `pack_revisions` row (author kind `agent`,
  the vessel, a `+/~/-` path message), so a bad pass can be read and rolled back like
  any pack; Settings › You (`/api/memory`, `MemoryPanel`) shows, edits and reverts it. The `memory`
  module serves both routes and the panel; where it is off, `/agent/memory` answers 404 and
  poseidon-init skips the sync. It is not a pack a vessel assembles: `ValidPackName` refuses it, `AllLatestLiveRevisions`
  skips it and `CanRead` gives it to its owner only. The sync is a three-way merge against the
  last-synced hashes and text (`.poseidon/memory-sync.json`): a path changed locally is pushed,
  merged by line with the gateway's copy when that changed too (both sides kept where the same lines
  clash), and every other path takes the gateway's copy. The push names the revision it read, and
  the gateway refuses it with 409 once a path it touches moved since, so the sync reads again
  instead of overwriting a sibling vessel's newer copy. The state records the owner, so a reassigned vessel drops the previous owner's memory
  instead of pushing it into the new one's. `POSEIDON_DISABLE_USER_MEMORY=1` opts out.
- **The `memory` module dreams; Claude Code's autoDream is off.** autoDream waits for five
  sessions in one pod's project directory, which a one-chat vessel never reaches, and its pass would
  race the sync, so `poseidon-init` writes `autoDreamEnabled: false`. Instead, once an owner's
  memory has five revisions past their last dream and a day has passed, the module spawns a `memory-dream`
  profile session on their Claude credential (no web, repos, secrets or memory sync;
  `claude-sonnet-5-5` unless `POSEIDON_MEMORY_DREAM_MODEL` in `modules.memory.env` names another model) that reads
  `/agent/memory/dream` and posts one rewrite from the revision it read. A rewrite touching a path synced
  after that revision is a 409, so a live chat's new memory is never lost; each lands as a
  `dream:` revision that Settings › You reverts like any other.
- **A lesson reaches other people's agents, and leaves again, without anybody approving it.** The dream nominates, over
  `/agent/memory/lessons`, the feedback or reference rules any colleague would need (`memory.lessons`, target `org` or
  `repo:<owner>/<name>`), with a **trigger**: an RE2 over the shell command where the trap bites. A lesson without one is never
  shown. It costs no context until a command matches, so the number of lessons does not matter to a session.
  - **In:** `open` becomes `live` once it has a trigger and two people's agents learned it on their own. A hit must quote
    the person's own memory file as it was when their dream started (`dreams.rev`), before that dream read anyone else's lesson,
    share words with the lesson, and only a dream may read lessons that are not live. That the quote says the same rule is still
    the dream's word: a dream turned by another person's open lesson could vouch for it, and the ways out below are what then ends it.
  - **Shown** by `poseidon-event` (`cmd/poseidon-init/lessons.go`), so on every harness whose shim hands on the context
    of a command (`harness-contract.md`): once per lesson, round and session, two per command, five per session. It arrives beside the
    command's result, so it is advice for a silent trap and never a guard. Restricted profiles and shared vessels get none.
  - **Scored** by the agent that read it: `POST …/{key}/helped`, `/off` or `/wrong`, one latest verdict per person. The key
    names the round in which the lesson is live, so a late report on an earlier trigger does not count. Silence
    counts for nothing. We tried judging past sessions from the tool log instead: silent traps leave little there, and the judge was
    often wrong. Asked directly, agents were right in every trial, on Claude, GPT and Gemini models.
  - **Out** (`gateway/modules/memory/lifecycle.go`, only what was said since the last change of status and in 30 days):
    `wrong` from two people, and from no fewer than it helped, retires it; `off` from two and from more than it helped takes its
    trigger away once and retires it the second time; 60 days without a `helped` retire it. While the module setting *Show lessons to agents* is off, that clock stands still.
  - **People** need not do anything. Settings › You › Lessons shows how each does, and who holds
    `core.manage-org-pack` may dismiss one, or promote it: a background chat folds it, without asking again, into the skill or rule that covers its topic.
    A repository's comes as a PR ready for review; an org pack's is live at once, as a revision anyone who may publish can revert.
    Only a lesson's text crosses between people. Who switches sharing off nominates nothing and still sees the others'.
