# Design: The version-control provider seam

- **Status:** Implemented; core is provider-neutral.
- **Code:** `pkg/vcsapi/`, `pkg/moduleapi/vcs.go`, `pkg/moduleapi/vcsprovider.go`, `pkg/vcsbus/`,
  `gateway/internal/agentapi/propen.go`, `gateway/internal/agentapi/secrets.go`,
  `gateway/internal/prlink/`, `gateway/internal/modhost/vcsprovider.go`, `gateway/server/vcs.go`.

Core outside `gateway/modules/` imports no version-control host SDK and holds no provider-specific
OAuth or installation token logic. Every VCS provider is a feature module compiling against
`pkg/moduleapi` and `pkg/vcsapi`: core ships `github` (`gateway/modules/github`, set up in
`website/src/content/docs/self-host/github.mdx`); GitLab, Forgejo or another host is a module of a deployment's own.

## The seam

| Piece | Direction | Who implements it |
|---|---|---|
| `moduleapi.VCS` (`h.VCS()`) | events in: PRs, pushes, tags, reviews, comments, check suites, pipelines | `pkg/vcsbus.Bus`; a provider module publishes, core and modules subscribe |
| `moduleapi.VCSProvider` (`h.VCSProvider()`) | what core lends a provider module: `Summon`, `LinkSpawned`, `TrackedPRs`, `Alert`, `AllowedNamespaces`, `ResolvePRs`, `OpenPRs`, `RegisterHints`, `RegisterWorkloadTokens` | core (`gateway/server/vcs.go`, `gateway/internal/modhost/vcsprovider.go`) |
| `moduleapi.PROpener` | PR open out, as the vessel's owner | provider module via `VCSProvider.OpenPRs` |
| `moduleapi.WorkloadTokenSource` | host-keyed git credentials in `GET /agent/secrets` (`vcs` array) | provider module via `VCSProvider.RegisterWorkloadTokens` |
| `moduleapi.VCSService` (`"vcs.provider"`) | shared `vcsapi.Provider` for other modules via `h.Services().Use` | provider module via `h.Services().Offer` |

A provider embeds `vcsapi.Unimplemented*` (one per interface it implements, answering `ErrUnsupported`), so a
method core adds later fails only at call time.

A person's `vcsapi.PersonClient.UpdatePullRequest` also closes or reopens a PR (`PullRequestEdit.State`, only
`open` or `closed`: a provider calls `ValidateState`, and one that cannot apply a non-nil `State` must refuse
the edit rather than report success); merging stays on the head-SHA-aware `MergePullRequest`.

## Security and fail-closed invariants

- **Pre-claimed VCSProvider modules fail closed.** Any enabled module declaring
  `Manifest.VCSProvider: true` pre-claims `OpenPRs` before `Migrate` and `Provision`. If it fails
  during `Requires`, `Migrate`, `Provision`, or `Mount`, `Host.PROpener` refuses `/agent/pr/open`
  with 503 rather than falling back.
- **Unknown enabled modules degrade `/health`.** If `POSEIDON_MODULES_ENABLED` names a module not
  compiled into the binary (e.g. stock core booted with `gitlab`), `/health` reports
  `unknownModules` and sets `status: "degraded"`.
- **Provider-qualified PR tracking.** Tracked PRs carry `(provider, repo, number)` and `verified`.
  `/agent/pr/open` records `verified: true`; self-reported `/agent/pr` hooks record `verified: false`
  and validate repo syntax. Session-marker body recovery requires `AuthorTrusted && AuthorID`
  matching the vessel owner.
- **An opened PR states what it waits for.** `/agent/pr/open` refuses a body without `waitsFor`
  (`[]` when it waits for none) and hands the list to modules on `PRLinked.WaitsFor`; core stores
  none of it. The module that keeps merge order takes it through `ClaimPRWaits`; when none running
  records it, the response's `waitsForError` says so.
- **An actor is a linked person or nobody.** The provider module resolves a webhook's actor by the
  account's immutable id (`Users.ByIdentity`), never its login, which can be renamed and reused.
- **Serialized per-person module credentials.** `usercreds.Store.ModuleKeys` serializes
  `Mutate` per `(prefix, secret)` via in-process mutex and Postgres
  advisory lock (`WithLock`).
- **Provider-neutral prompts.** `prlink/deliver.go` and `agentapi/pr_alert.go` inject CLI/API
  snippets via `PRHintsFunc` (`RegisterHints`), falling back to neutral prose with no hardcoded
  `gh` commands or module routes.
