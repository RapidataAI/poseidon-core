# Extension contracts

Every surface out-of-tree code builds on, who owns it, how it is versioned and what a change to
it may do. Poseidon is pre-1.0 (see the upgrade policy on the Helm page), so any release *may*
break a contract; this page says which breaks are caught where, and what we promise not to do.

## Version skew we support

One deployment runs one tag of `gateway`, `operator`, `platform`, the dashboard and every module
image. Two kinds of skew still happen and every change must survive them:

| Skew | Why it exists | Rule |
| --- | --- | --- |
| New gateway/operator, older platform + module images in a vessel | a vessel keeps the platform and module images it was stamped with until a wake repins it (`operator/internal/controller/vessel_platform.go`): never while pinned, never with `repinOnWake` off. A repin moves platform, org image and module images together | the control plane keeps every env var, route, JSON field and event an older platform still sends or reads, until no supported platform reads it. A pod-side reader drops its dependency first; the control plane stops providing it a release later |
| Old gateway replica or old dashboard tab during a rolling update | Deployments roll, tabs stay open | a new value written to a CR or row must be readable by the previous release; a value an old tab or replica sends must still be accepted |
| Stored data from earlier releases | Vessel CRs, Postgres rows, archived transcripts | readers accept every representation ever written (for example `moduleapi.IsNativeProvider` accepts both `claude` and `native`, while only `claude` is written); the CRD is only loosened, never tightened on a stored field |

## Compile-time contracts (Go, npm)

A change shows up when you bump the tag and build. `make apidiff` (the *Module API compatibility* check) fails a
pull request that breaks a package in `hack/apidiff/packages.txt` against the last tag, unless it carries the
`breaking` label. That list is core's public Go API, kept by hand: `moduletree.Check` fails an out-of-tree module that
imports a core package it lacks, and `hack/apidiff/derive.sh <downstream dir>...` names what those repositories import beyond it.

| Surface | Promise |
| --- | --- |
| `pkg/moduleapi` (+ `moduletest`), `pkg/harness` (+ `harnesstest`), `gateway/server/servertest` | Interfaces a module **implements** are frozen: new behaviour arrives as an optional interface detected by type assertion, or on a `…Unimplemented` base you embed (`vcsapi.Unimplemented*`, `writerunsapi.BaseProvider`). Interfaces core implements for you (`Host` and friends) may grow. A new harness capability is never mandatory; a missing one is `Unsupported`. |
| Shared services (`vcsapi`, `chatapi`, `dumpapi`, `threadsapi`, `splitsapi`, `tokendrawapi`, `writerunsapi`) | Reach them through the package's typed `Offer`/`Use` (a `moduleapi.ServiceKey[T]`); an offer of the wrong type fails the module's Provision instead of switching the feature off. |
| Other `pkg/*` packages | Compatible within a release line when `hack/apidiff/packages.txt` lists them. One it does not list is core's own and may change without notice. |
| `api/v1alpha1` | Types and deepcopy only. See *Vessel CRD* below. |
| `operator/run`, `operator/all`, `operator/podkit`, `gateway/server.{Options,Main,CheckModules}` | Called by the `main.go` that `poseidon-build` generates; renaming one breaks every deployment's build. |
| `@poseidon/dashboard/sdk` | Pinned to the same tag; the one supported import for a module's UI. `@poseidon/dashboard/sdk-boundary`'s `findSdkViolations` fails a repo's import of anything else under `src/` beyond its shrink-only todo list (tests, stories and mocks may). |

## Runtime contracts (files, HTTP, env)

These fail at runtime, so each carries a version or a rule for unknown values.

| Surface | Defined in | Version | Unknown values |
| --- | --- | --- | --- |
| `module.json` in a module vessel image | `cmd/poseidon-init/modules.go` | `apiVersion` 1–2; hooks need 2 | lint rejects unknown keys and v1 with hooks; the pod mounts a v1 image with hooks but skips them, and `doctor` names it |
| Module hooks (`hooks` in `module.json`) | `pkg/harness` events | keyed by canonical event, the event on stdin, MCP tools matched as `mcp/<server>/<tool>`; `poseidon-event` is the one dispatcher for every harness ([harness-contract.md](harness-contract.md)) | an unknown event key fails lint |
| `harness.json` and the harness directory | `pkg/harness.Manifest`, [harness-contract.md](harness-contract.md) | `apiVersion` 1 (missing reads as 1) | `lint-module` rejects unknown keys, the pod ignores them; a boot stage a harness doesn't support exits 64; shell reads fields through `poseidon-init harness-field` |
| Pack layout, `pack.yaml`, skill and rule frontmatter | `pkg/packs`, [packs-and-context.md](packs-and-context.md) | none; additive keys only | lint warns, the pod ignores |
| `mcp/<id>.yaml` | `pkg/mcpspec` | none; additive keys only | publish rejects, the pod ignores the key and keeps the server. `requires:` here names env vars, and stays |
| `/agent/*` HTTP API | `gateway/internal/agentapi`, `pkg/moduleapi` routes | none; fields are only added | `/agent/events` answers 202 to an event name it doesn't know and drops it |
| Vessel pod env | `operator/internal/controller/vessel_pods.go` | none | removed only after the platform stopped reading it (see skew) |
| Helm values | `helm/poseidon/values.schema.json` (closed) | chart version = tag | a removed or renamed key fails the render; [UPGRADING.md](../../helm/poseidon/UPGRADING.md) names its replacement |
| Module database schema | `migrations/` per module, `pkg/moduletree` | forward-only, `LATEST` names the newest up migration | — |
| `helm/module-settings.yaml`, `helm/core-keys.yaml` in a module source | `moduleapi.HelmSetting`, `cmd/poseidon-build/values.go` | none; additive keys only | the chart's schema refuses an unknown key; the build refuses a path core's chart lacks |
| `poseidon.yaml` | `cmd/poseidon-build` | none yet | the build refuses unknown keys |

## Vessel CRD

`poseidon.codes/v1alpha1`, no conversion webhook. A field is added, or its validation loosened;
a stored field is never tightened or renamed in place. `status.pendingPrompts`, `pendingRuns` and
`pendingRetitles` are the gateway's work queue: tools that back up and restore CRs lose queued
prompts. JSON names are the contract, Go field names are not.
