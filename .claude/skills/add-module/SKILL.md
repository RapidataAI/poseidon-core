---
name: add-module
description: Create a Poseidon feature module end to end — Go package, schema, routes per surface, workers, dashboard UI, Helm switch, CODEOWNERS — or move an existing feature into one. Use for "make X a module", "add a module for Y", "extract feature Z out of core". NOT for a change inside an existing module.
---

# Add a feature module

`docs/design/modules.md` is the contract; read it first. Copy the shape of `gateway/modules/memory` (Go package,
migrations, `sqlc.yaml` block) and `frontend/src/modules/write-runs` (page, nav tab, icons). Below, `<id>` is the
module id (`feature-requests`) and `<schema>` its database schema (`feature_requests`).

Run `go test ./gateway/modules/ ./gateway/server/` after each step: it names the next file to fix. It does not
notice the mistakes below.

## What no test catches

- **The module runs nowhere until a deployment switches it on** (step 10). If you move an existing feature, the
  deployment's switch must land before the release that moves it, or the deploy drops the feature.
- **A new method or slot often duplicates one that exists.** Grep `pkg/moduleapi` and `frontend/src/modules/types.ts`
  first. If the seam really is missing, add a typed one to `pkg/moduleapi`, implemented in `gateway/internal/modhost`
  and `moduletest`, before you build on it.
- **The gateway drops a chat note whose kind prefix is unclaimed.** Claim it in `Provision` with
  `h.Chats().Kinds("<prefix>")`. Only a `moduletest` test of yours that posts the note fails without it.
- **Ids are permanent**: the module id, a nav tab's id (a localStorage key) and a `ChatAction.Kind` (stored in the
  database) can never be renamed.
- **A registration behind an env var or `h.DB()` is not exercised** by the tree test, which has neither. Give each such
  branch its own `moduletest.WithEnv` or `WithDB` test.
- **The spawner checks no permission, and a spawn can rename a person.** Check `h.Authz().Can` before `h.Spawner()`. A
  non-empty `OwnerName` replaces the person's name, so leave it empty or pass the name `h.Users().Lookup` returns.
- **sqlc leaves stale files behind.** `git rm` the generated file of a query file you moved or deleted.

## Steps

1. **Pick the id and owners.** The id is lower-case words joined by `-`. Owners are GitHub handles.

2. **Write `gateway/modules/<id>/module.go`.**
   ```go
   //go:embed migrations/*.sql
   var migrations embed.FS

   func New() moduleapi.Module { return module{} }

   func (module) Manifest() moduleapi.Manifest {
   	files, err := fs.Sub(migrations, "migrations")
   	if err != nil { panic(err) }
   	return moduleapi.Manifest{ID: "<id>", Title: "<Title>", Owners: []string{"@owner"},
   		Migrations: files, Paths: moduleapi.Paths{Dashboard: []string{"/api/<id>"}, Agent: []string{"/agent/<id>"}}}
   }
   ```
   Import only `pkg/...`, `api/v1alpha1`, `operator/podkit`, third-party packages and your own. A store takes `h.DB()`.

3. **Register it** in `gateway/modules/all/core.go`. An out-of-tree module lives in its own repository, whose
   `AGENTS.md` maps these paths, and a deployment compiles it in through `poseidon.yaml`
   (`docs/design/modules.md#building-a-deployment`).

4. **Write the migrations**, `migrations/000001_<name>.up.sql` and `.down.sql`, and put the newest one's name in
   `migrations/LATEST`. Qualify every table with `<schema>`. Never `CREATE SCHEMA`, because the host creates it.
   Each file is one transaction and must be safe to run again after a failure (`IF NOT EXISTS`, guarded `DO`
   blocks), because the host retries it. Foreign keys may point from the module to core, never back.

5. **Write the queries** in `queries/*.sql`, plus `sqlc_schema.sql` (`CREATE SCHEMA <schema>;`, which only sqlc reads)
   and a block in `sqlc.yaml`. Run `make sqlc-generate`. Read tracked work through the `public.work_v` view.

6. **Register the routes in `Provision(ctx, h)`**, all under the declared `Paths`.
   - `h.Dashboard()` routes have a signed-in `moduleapi.ViewerFromContext(ctx)`. Key rows by `UserID`, not by email.
   - `h.Agent().Handle(pattern, handler, note)` takes `moduleapi.Noted(describe)`, `Quiet("why")` or `InHandler()`.
     Credit what the caller creates to `Viewer.VesselOwnerID`. Give each route its shared-vessel verdict in
     `Manifest.Shared`.
   - `h.Webhook()` and `h.Public()` have no authentication. Verify a webhook's signature with `pkg/webhooksig`.
   - Answer JSON with `moduleapi.WriteJSON` and `WriteError`.
   - Use core's services instead of reaching around them: `h.Spawner()`, `h.Conversations()`, `h.Work()`,
     `h.Inbox()`, `h.Users()`, `h.Authz()`, `h.VCS()` (subscribe to PR events, do not poll), `h.Vault()` for a
     person's OAuth grant. "Core services for modules" in the contract explains each.
   - List what you use of `moduleapi.HostSeams` (`h.Work()`, `h.Conversations()`, `h.Person()`, …) in `Manifest.Seams`.

7. **Start loops with `h.Worker("name", func(ctx) {...})`**, never with `go`, so they run on one replica only. Return
   only when `ctx` is done, because an early return restarts the loop.

8. **Build the dashboard UI** in `frontend/src/modules/<id>/`: `index.tsx` (`defineModule`), `api.ts`, an import-free
   `types.ts`, `mock.ts`, and a story for each page and overlay. Add it to `MODULES` in `frontend/vite.config.ts`, and to
   `src/modules/core.ts` if every deployment should get it. An out-of-tree module imports only
   `@poseidon/dashboard/sdk`.

9. **Add the Helm switch**: `modules.<id>.enabled: false` and the id under `modules.compiled` in
   `helm/poseidon/values.yaml`, its block in the schema, and the id in `.env.example`'s `POSEIDON_MODULES_ENABLED`. Follow
   `.claude/rules/helm-config.md` for its settings. Declare each one in `Manifest.Settings` (`{Env: "X", Kind: …, Helm: "quotas.max"}`, which core's chart
   renders from `modules.<id>.quotas.max`) and read it with `h.Settings()`; an undeclared read fails its tests.

10. **Switch it on where it should run.** In the deployment's repo, set `modules.<id>.enabled: true` in the same change
    as the image and chart pins that compile the id; a values block for an id the image lacks fails the render. Before
    merging, check that the deployment's current `main` names every module (needs `helm`):
    ```bash
    POSEIDON_DEPLOY_VALUES=<deployment values.yaml> go test ./gateway/server -run TestEveryDeploymentNamesEveryModule
    ```

11. **Add CODEOWNERS lines** for `/gateway/modules/<id>/`, `/frontend/src/modules/<id>/` and, if it has any,
    `/packs/modules/<id>/`: the manifest's owners plus the owner on the file's `*` line. Agent skills and rules go in that last
    directory without a `requires:` key (`.claude/skills/develop-poseidon-skill/SKILL.md`).

12. **Test it** with `pkg/moduleapi/moduletest`. Keep one fresh-database migration test per module.
    ```go
    pool := moduletest.Database(t, New()) // skips without POSEIDON_TEST_DATABASE_URL
    host := moduletest.New(t, New(), moduletest.WithDB(pool))
    rec := host.Do(&moduleapi.Viewer{Email: "a@example.com", Surface: moduleapi.SurfaceDashboard}, "GET", "/api/<id>", "")
    ```
    Then run the verify block in `AGENTS.md`, including `hack/dbtests.sh` and the story checks.

## Moving an existing feature out of core

- **Nothing a person or another service sees may change**: URLs, status codes, error bodies, JSON fields, SSE events, env var
  names, metric names, the `poseidon.codes/source` label, chat-note kinds and texts, tab ids and their order.
  Skills in running vessels call these URLs. If a Helm key moves to `modules.<id>`, add its row to
  `helm/poseidon/UPGRADING.md` and compare the gateway env rendered with the deployment's values before and after.
- **Delete core's copy in the same change**: its routes in `gateway/server` and its `/agent` entries in
  `agentapi.NotedRoutes`, `InHandlerNotedRoutes` or `QuietRoutes`.
- **Move a table or column in one module migration** and leave no view or trigger in `public`. First find every core
  reader (queries, raw SQL, foreign keys) and route it through a `pkg/moduleapi` seam. "Database: one schema per
  module" in the contract has the exact recipe, including the sqlc-only file that makes core forget the table.
- **Keep the moved code's comments as they are**, so git follows the rename.
