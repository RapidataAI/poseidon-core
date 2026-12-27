# Poseidon

<!-- CLAUDE.md is a symlink to this file; edit AGENTS.md. -->

Poseidon is an agent orchestrator. People start sessions from the web dashboard or an integration module.
The gateway (`gateway/`) creates a `Vessel` custom resource, the operator (`operator/`) reconciles it into an
ephemeral Kubernetes pod, and the pod (`vessel/`, `cmd/poseidon-init`) runs an agent harness in tmux.

## Verify as CI does

```bash
make test                     # chart tests skip themselves without helm, DB-backed ones without POSEIDON_TEST_DATABASE_URL
make sqlc-diff lint lint-shell vulncheck
(cd cmd/poseidon-build && go vet ./... && go test ./...)   # its own Go module, which make test skips
./hack/check-docs-sync.sh && ./hack/check-env-example.sh && ./hack/check-context-budget.sh && ./hack/check-packs-platform-only.sh
node --test .github/scripts/*.test.cjs
npm --prefix website ci --ignore-scripts && node website/scripts/check-sources.mjs   # a file you moved may be a docs source
(cd frontend && npm ci && npm run build && npm run build:package && npm run lint && npm test)
```

DB-backed tests run each package on its own database clone:

```bash
docker run -d -e POSTGRES_PASSWORD=pw -p 55432:5432 postgres:17   # a vessel may already use 5432
POSEIDON_TEST_DATABASE_URL="postgres://postgres:pw@localhost:55432/poseidon_test?sslmode=disable" \
  PGPASSWORD=pw ./hack/dbtests.sh [package dirs]
```

- Commit with `git commit -s`: CI refuses a commit without `Signed-off-by`.
- Inside a vessel, run the `cmd/poseidon-init` tests under `env -i HOME=$HOME PATH=$PATH`, because the
  vessel's own environment leaks into them and fails some.
- `npm run build` in `frontend/` deletes the tracked `gateway/internal/web/dist/.gitkeep`; restore it with
  `git checkout` before committing.
- After editing `api/v1alpha1/*_types.go`, run `make manifests generate`, then copy
  `config/crd/bases/poseidon.codes_vessels.yaml` over `helm/poseidon/templates/crds/vessel-crd.yaml`. No check
  notices a stale copy, and the chart then installs the old CRD.
- An incompatible change to a package listed in `hack/apidiff/packages.txt` needs the `breaking` label on its
  PR, because modules in other repositories compile against it (`make apidiff`).

## Where a change goes

- **Core (this repo)** holds the mechanism every deployment needs. It is open source and vendor-neutral: name
  no organization, its hosts, or a product, except in the module or provider that plugs that product in.
- **A shared module repository** holds an optional feature any deployment may switch on. It builds on
  `pkg/moduleapi`; if it needs something core lacks, core gets a typed, neutral seam.
- **A deployment's own repo or org pack** holds one organization's tables, people and conventions. A skill that
  calls a platform tool is still org work when its body is one organization's data.

Skills for this repo, to read before the work: `.claude/skills/add-module/SKILL.md` (a new module, or a feature
moved into one), `.claude/skills/develop-poseidon-skill/SKILL.md` (a skill or rule under `packs/`) and
`.claude/rules/helm-config.md` (a Helm value or env var).

## Rules the code does not show

`docs/design/` has one file per area with the reasoning and past incidents. Read the matching one before you
change that area: `identity.md` and `authz.md` for access, `vessel-runtime.md` for pods and sleep, `chat.md` for
chats and sharing, `harness-contract.md` for agents, `modules.md` for modules, `contracts.md` for anything
another repository or an older running vessel reads.

- Check a named permission with `Can`, never a role, because deployments define their own roles.
- A new way to start or prompt a session must check maintenance mode (`gateway/internal/maintenance`).
- Never decide anything by an id's prefix; look the record up (`pkg/ids`).
- A failure to expose a session's URL is logged and must never stop the session from running.
- Secrets reach a vessel as env vars in memory and are never written to its persistent disk.
- A chat's state comes only from `chatstate.Derive`. Do not work it out again in a handler or in the dashboard.
- A prompt the gateway injects must not show up as the person's own message: register it with
  `h.Chats().Relay` or, in core, `isRelayPromptEcho`.
- An interface that modules implement never gains a method. Add an optional interface that core detects.
- A vessel that reads untrusted input runs under a restricted profile (`Manifest.Profiles`).
- A module's embedded `profiles/` only seeds a pack that lacks that profile. To change a live one, publish the pack too.
- OTLP attribute names are read by dashboards in other repositories, so renaming one breaks them silently.

Dashboard (`frontend/`):

- A shortcut is a command in `src/lib/keymap.ts`, not a `keydown` listener. Text uses the `type-*` styles in
  `src/index.css`, not `text-[Npx]`. Theme-dependent code branches on `data-scheme`, never on a theme's name.
- An action that is easy to hit by mistake gets an undo (`actLater`), not a confirmation dialog. A click whose
  result the client can predict shows it at once (`src/lib/optimistic.ts`).
- Every overlay has a story. `npm run test:stories` checks stories at narrow widths against a Storybook you
  built and served (`npm run build-storybook`, then `npm run preview-storybook`).

## What each entry point creates

A **chat** is the conversation, a **vessel** is the pod and its `vessels` row, and a vessel is **tracked work** only
once that row has a `work_state`. **A conversation is not tracked work**: a vessel becomes tracked when it opens a PR,
proposes a split, or a person or module tracks it, never because someone talked to it. A new chat makes a chat and an
untracked vessel. An approved split makes a chat and a tracked vessel per subtask, under its flagship, or at top
level when the subtask is `detached`.

## Writing tests

A test earns its place by catching a regression nothing else catches.

- A new case of an existing behaviour is a row in that surface's table test, not a new top-level test.
- Test a behaviour once, at the route. Do not repeat it for the helper, the store or the handler below it.
- Write no test for a shipped one-time data migration, a compatibility path, log wording, a module's manifest
  (`gateway/modules/modules_test.go` checks them all) or a mock's own fixtures.
- Every assertion must be one production code can fail.

## Run it locally

```bash
docker compose up -d gateway-db
DATABASE_URL="postgres://poseidon:poseidon@localhost:5432/poseidon?sslmode=disable" POSEIDON_AUTH_DISABLED=true \
  POSEIDON_MODULES_ENABLED=claude,splits,threads go run ./gateway/cmd   # uses your current kubeconfig
cd frontend && npm run dev        # proxies to that gateway; npm run dev:mock needs no gateway
```

With `POSEIDON_MODULES_ENABLED` unset the gateway runs no module; `.env.example` lists them all.
