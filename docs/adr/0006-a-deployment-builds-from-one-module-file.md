# A deployment builds from one module file

Modules are compiled in (docs/design/modules.md), so a deployment that adds one out-of-tree module writes its own
build: a gateway `main.go` and `go.mod`, a Vite config listing every module's UI, a `package.json`, an operator
`main.go` for any harness, Dockerfiles that copy packs into the gateway and the platform, CI that builds each
module's vessel image, and the Helm keys (`images.*`, `modules.<id>.vesselImage`, `vesselExposures`) that describe
the result. All of that repeats what the modules' code already says, and each core or module upgrade touches it
by hand. Caddy has the same shape and the same answer: nobody writes Caddy's `main.go`; `xcaddy build --with`
does.

## Decision

A deployment names its modules in one file, and `poseidon-build` (`cmd/poseidon-build`, released with core)
generates everything else.

- **`poseidon.yaml` is the only hand-written build input**: the core release, the registry, where the generated
  values go, and each source as a git URL, a version (`ref`), the commit it resolved to, an optional path to its Go
  module and the module ids compiled in from it. Version and commit sit side by side, so Renovate bumps both and
  `poseidon-build update` pins them by hand; a tag that later names another commit fails the build. A source is any
  repository laid out as `modules/<id>/` (`func New() moduleapi.Module`, optional `web/`, `image/` and
  `operator/`) with optional `packs/modules/<id>/`; nothing in it names the builder.
- **The builder derives, it does not ask.** It reads `Manifest.Vessel`, `Manifest.Agents` and `Requires` from a
  generated probe of the compiled set, and refuses what the gateway, the operator or the chart would refuse at
  boot, plus a module whose directory, image, harness or adapter disagree with its manifest.
- **One generated file is committed beside it**: the values file, holding the image refs and the vessel keys. The
  tag is a hash of the normalised `poseidon.yaml`, so a new module id or commit is a new tag; a tag is never
  overwritten. A build whose committed values are stale fails, unless the workflow's refresh job, which runs no
  source code, commits build's checked output back to a bot's branch.
- **Unchanged modules keep their digest.** Publish tags each module image with a hash of its inputs (source
  commit, path, id, core) and copies that image into later builds whose inputs match, so a bump elsewhere moves
  no module image; builds are also timestamp-reproducible. Everything is linux/amd64, as core's
  images are.
- **Helm keeps runtime choices only.** `modules.<id>.enabled`, env and secrets stay hand-written; switching a
  compiled-in module on or off needs no rebuild.
- **A source's code never runs beside a credential.** Fetch holds the git read token and runs no source code;
  build runs it (the probe, the dashboard, the module images) with no credentials; publish holds the push token,
  takes names and the tag from the committed `poseidon.yaml`, and runs no source code. Adding a source still trusts it fully
  in the gateway, the operator and the dashboard: `modules:` is required so its other modules never compile in.
- **Core changes nothing at runtime.** The chart, the operator's module list and `ModuleImageRef` stay; core adds
  `operator/all` (its stock operator options, which a generated operator extends) and `server.CheckModules`.

Rejected: a gateway that writes the module set into a ConfigMap for the operator (a second source of truth during
rollouts, and a cutover that strips module images from waking vessels); per-module image tags (a module would
run beside another release's platform); drivers read from the pod's harness directory (`operator/` adapters are
small Go and stay compiled in).

## Amendment: a deployment's own modules (2026-12)

A deployment whose own modules sit in the same repository as `poseidon.yaml` builds them as a `local:` source,
from its checkout, at a release tag.

- **`local:` needs `tag: release`.** A local tree changes while `poseidon.yaml` stays the same, so the hashed tag
  would name two builds. Publish takes the tag (`-tag`, a git tag on HEAD); the values carry repositories and no
  tags, the deployment pins the tag, and `global.requireChartTag` makes core's chart refuse a gateway, operator or platform pin other
  than its own release. Fetch never clones a local source, so no token sits beside its code.
- **Composition stays in the deployment.** A local source's `compose/` package exports
  `Gateway(*server.Options)`, which the generated gateway and the probe both call after the generated options: it
  may replace a module under its id and add KubeTypes, never change the module set or set `Web`.
- **More parts derive from directories.** `modules/<id>/bin/<name>/` builds into the gateway image as
  `/<id>-<name>`; `modules/<id>/hooks.yaml` is a Helm template of the module's hooks, copied into
  `modules.<id>.hooksTemplate` and rendered by core's chart (ADR 0004); a source's `sidebar/org.rules` becomes
  `gateway.sidebar.orgRules`; an `index.ts` `AFTER` places a module after another in the dashboard.
- **The dashboard is a locked npm workspace** of core's frontend and each source's packed `package.json` files,
  so a module's relative imports into its own repository resolve, a dependency on core or another source never
  reaches a registry, and `poseidon.dashboard-lock.json` beside the values pins the rest. Refresh resolves that
  lockfile itself, without install scripts, and checks the values' hooks and rules against the sources.
- **Registries.** A registry ending in `-` is a name prefix; `mirrors` get every image by digest. Publish pushes
  only on a 404, reconciles each mirror on its own, and pushes the gateway last.

