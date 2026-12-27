# Shared-vessel sandbox policy

When a vessel can be driven by anyone besides its owner (a collaborator share, a non-owner chat or turn, an ownership transfer, a split child of a shared vessel, or a relayed `/agent/message` from a shared vessel), Poseidon enforces a gateway-side capability policy.

## Threat model

- **Adversary:** an org collaborator with full control of the shared agent/pod (prompt injection, bash, direct `/agent/*` calls with the vessel's bearer token).
- **Boundary:** the vessel/pod. All guardrails live on the gateway; nothing is trusted to the pod.
- **Sticky mode (`vessels.shared_ever`):** once shared, transferred, or spawned from a shared parent, a vessel remains in shared mode even after shares are removed, because collaborator state may remain on the PVC. Ownership transfer also clears `vessels.shared_policy`. A dashboard poster whose share is removed loses access, but any post still keeps the vessel shared.
- **Fail closed:** nil/unresolved policy denies all capabilities; missing owner resolves to `DenyAll()`; DB errors, malformed JSONB, or non-boolean values return `503`.
- **Admin downgrade:** a shared vessel owned by an admin loses admin maintenance exemption, live org-pack publish, org-secret writes, and admin approval/start bypasses on write-runs.
- **No cross-vessel poisoning:** `personal-memory`, `personal-secrets`, and `personal-packs` are read-only in shared mode even when an org raises the ceiling; writes are always refused so a collaborator cannot poison the owner's private vessels.

## Resolution hierarchy

Every capability resolves as:

```
effective(k) = ceilingAllows(k) && (vesselOverride[k] ?? userPref[k] ?? orgDefaults[k] ?? false)
```

1. **Org ceiling & defaults** (`sharedPolicy.{ceiling,defaults}` in Helm → `POSEIDON_SHARED_POLICY` JSON). Startup fails fast if `defaults ⊈ ceiling` or any unknown/reserved key appears. `ceiling` accepts `mcp:*` and `module:*` (overridden by explicit `mcp:<id>` and `module:<id>.<name>` entries); `defaults`, user preferences, and vessel overrides accept explicit keys only.
2. **Owner preferences** (`user_profiles.shared_policy` jsonb, sparse `map[string]bool`).
3. **Per-vessel overrides** (`vessels.shared_policy` jsonb, sparse `map[string]bool`).

Clamped on read and validated (`400`) on `PATCH`.

## Capabilities

| Key | Shared-mode effect | Default ceiling | Default |
| --- | --- | --- | --- |
| `org-repo-pr` | Draft-only `POST /agent/pr/open` to `AllowedNamespaces` org repos | `true` | `true` |
| `write-runs` | `write-runs` module: `POST /agent/run/{propose,start}` (owner-only approval & start) | `true` | `true` |
| `splits` | `splits` module: `POST /agent/spawn` (always human-gated, owner-only approval; children inherit `shared_ever`) | `true` | `true` |
| `message` | `splits` module: `POST /agent/message` (stamps `sharedRelay: true` on target turn) | `true` | `false` |
| `mcp:<id>` | `/agent/mcp/<id>` proxy & change sets (writes always held; `tools.unheld` disabled; `/agent/mcp/changes/propose` always 403; allows dashboard collaborator, terminal, and internal relay turns while still refusing external/unproven/stakeholder senders) | `mcp:*: true` | `false` |
| `module:<id>.<name>` | A module's own setting (`Manifest.Shared.Capabilities`): its `Gated` routes answer `403 shared_session` until it is on, and its `Checked` handlers read it (listed under **Modules** in the Share settings) | `module:*: true` | `false` |
| `personal-repo-pr` | Draft-only `POST /agent/pr/open` to owner's personal namespace | `false` | `false` |
| `dump-public` | `dump` module: `POST/PUT /agent/dump?public=true` or `?publish=true` (private `<owner>/shared/<vessel>` dump is always allowed) | `false` | `false` |
| `other-sessions` | Owner's other vessels, transcripts, sibling keepalive, and PR takeover/unlink | `false` | `false` |
| `personal-memory` | `memory` module: read-only `GET /agent/memory*` | `false` | `false` |
| `personal-secrets` | Read-only user-layer secrets in `GET /agent/secrets` (org-layer always included) | `false` | `false` |
| `personal-packs` | Read-only `GET /agent/packs/user/*` and `user/` pack in `/agent/snapshot` & `/agent/packs` | `false` | `false` |

Core declares five of these (`sharedpolicy.CoreCapabilities`); the rest are modules' `Manifest.Shared.Capabilities`,
the older ones `Bare: true`, keeping their bare key so stored overrides still match. The gateway parses `POSEIDON_SHARED_POLICY`
against core's and every compiled module's settings, on or off: an unknown bare key fails the boot, a `module:` key
passes by its form. A `Bare` setting's `Ceiling` and `Default` are its column values above; a namespaced one
sits under `module:*` and starts off.

## Dashboard API & UI

- `GET` / `PATCH /api/user/shared-policy` — owner personal defaults (Settings › Sharing). The response's
  `capabilities` lists core's settings and `moduleCapabilities` the enabled modules', which the Share settings draw.
- `GET` / `PATCH /api/sessions/{id}/shared-policy` — per-vessel overrides (Share panel in the chat drawer). Enforces a live vessel-owner check on every request (never cached grants, never admin bypass); `null` values in `overrides` delete the override to inherit from the layer above.

## Module routes

The central gate classifies core's own `/agent/*` routes (`TestEveryAgentRouteClassifiedForSharedGate`). A module
says what each of its agent routes does for a shared vessel in `Manifest.Shared` (an entry without a method covers
every method on its path):

- `Gated` routes answer `403 shared_session` from the host, before the handler runs, unless the policy allows the
  module capability they name. A capability is a setting like any other here: off by default, turned on by the org,
  the owner or one session in the Share settings. A module never refuses a shared vessel outright.
- `Checked` routes read `Viewer.SharedPolicy` in the handler, usually `Allowed(manifest.SharedKey(name))`.
- `Allowed` routes serve a shared vessel like a private one.
- `AllowedUnder` allows a whole prefix, now and later, only with why nothing under it hands out the owner's
  credentials or acts as the owner, and no other entry may sit under it.

A deployment runs `moduletree.CheckSharedRoutes` over its own modules: every agent route they register has exactly one
verdict, so a new route fails the tree test until its module decides. The tree's `SharedAllowed` holds the
deployment's exact exceptions, never a prefix. `SharedOptions` configures a module whose routes depend on env or
services. A route registered only with a database, a bucket or another module's service is not compiled by the test:
its module declares it anyway, the test cannot see a typo there, and the gateway logs (warn) a declaration that names
no registered route.

## Runtime revocation & non-goals

Gateway policy governs subsequent `/agent/*` calls and future boots/refreshes; already-delivered env vars or pack files inside a running pod require a session restart. Settings writes are last-write-wins (no CAS revision hashes), and pre-existing surfaces outside this policy (VCS workload token repo scoping, boot-time module credentials, read-only dump serving) remain unchanged.
