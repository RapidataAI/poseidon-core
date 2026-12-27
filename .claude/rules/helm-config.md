---
paths:
  - "helm/**"
  - ".env.example"
  - "gateway/server/*chart*"
  - "docs/design/**"
  - "README.md"
---

# Helm values and environment variables

## Where a key goes

- A feature module's setting goes under `modules.<id>.*`: name its key in the manifest (`Setting.Helm`, or `SecretRef` for a
  Secret) and core's chart renders it. Only a computed value, or one whose `""` means something, goes in the module's hooks
  (`helm/poseidon/files/hooks/<id>.yaml` for a core module). Never add a module key under `gateway.*` or `vessel.*`.
- How a write run executes is core (`vessel.runner.*`, `vessel.connectors`); what it may do is `modules.write-runs.*`.
- A subsystem several parts share gets a top-level block (`ingress.*`, `storage.*`, `vcs.*`, `secrets.*`).
- `gateway.*` is only for the core gateway's own runtime. `gatewayCoreKeys` in
  `gateway/modules/gatewayvalues_test.go` lists what it may hold; removing a key means removing it there too.
- Keep cloud and provider differences behind a neutral switch (`storage.backend`, `ingress.provider`,
  `secrets.mode`), with the provider's own keys in a block under it (`storage.s3.*`).

## What changes together

One PR updates `values.yaml`, `values.schema.json`, the templates, `.env.example`, and every page of `docs/`,
`README.md` and `website/` that names the setting. No check finds a stale page.

- The schema is closed except for Kubernetes passthrough and the `modules.<id>` block of a module core does not ship, so
  a default it lacks fails `helm lint`. A core module's block also refers to the hook
  schemas `go run ./hack/gen-module-schema` prints, held once under `definitions`.
- A module declares each env var it reads in `Manifest.Settings` with a literal name, which
  `hack/check-env-example.sh` reads. After changing one with a Helm key, regenerate the list the chart renders:
  `go test ./gateway/modules -run TestModuleTree -update-module-settings`.
- In core, an env var read through an injected `getenv` function is invisible to `hack/check-env-example.sh` until you add
  it to `core_extra_names` there.
- Gate a core module's objects on the `poseidon.moduleOn` helper. `.enabled` alone misses modules that
  `modules.preset` switches on.

## Removing or renaming a key

Delete the old key everywhere, including `values-quickstart.yaml`, and add a row with its replacement to
`helm/poseidon/UPGRADING.md`. Do not read both keys and do not add a `hasKey` + `fail` guard: the closed schema
already rejects the old key, while a silent fallback hides values a deployment still has to fix.

## Verify

Add a row to the matching `gateway/server/*_chart_test.go` for the rendered output and for each new template
`fail`. With `helm` on `PATH`:

```bash
go test ./gateway/modules/... ./gateway/server/... ./hack/gen-module-schema/
./hack/check-env-example.sh
helm lint --strict helm/poseidon --set gateway.packs.org=example --set gateway.publicURL=https://poseidon.example
helm template poseidon helm/poseidon --set modules.preset=core --set gateway.packs.org=example --set gateway.publicURL=https://poseidon.example > /dev/null
```
