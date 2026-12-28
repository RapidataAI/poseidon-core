# Upgrading your values

`values.schema.json` is closed: a key no chart reads fails `helm template` with
`additional properties '<key>' not allowed`. Helm prints no schema descriptions, so this table names
where each removed key went. Each row is a key the chart once read; the left column is the path the
error names.

| Removed key | Replacement |
|---|---|
| `ghcr.*` | `imagePullSecret.*`, same keys and defaults (`secretName: ghcr-pull-secret`, `tokenRemoteKey: poseidon-ghcr-token`) plus `server` (default `ghcr.io`): rename the block and nothing else changes |
| `gatewayDb.enabled` | none: the gateway always reads `DATABASE_URL` from `database.urlSecretName`/`urlSecretKey`; drop a `DATABASE_URL` you set in `gateway.extraEnv`, which server-side apply rejects as a duplicate |
| `gatewayDb.*` | `database.*` |
| `gateway.oidc.session.notBefore` | none: delete it |
| `runCredentials.*` | `modules.write-runs.credentials.*`, read only while `modules.write-runs` runs |
| `secretStore.{create,projectID,serviceAccountName}` | `secrets.secretStore.*` |
| `vessel.clusterIssuer` | `ingress.clusterIssuer` |
| `gateway.externalIngress.*` | `ingress.external.*` |
| `gateway.gitAuthor.*` | `vcs.gitAuthor.*` |
| `gateway.mcpOAuthClients`, `gateway.mcpOAuth.publicRedirectURL` | `modules.mcp.oauthClients`, `modules.mcp.oauthPublicRedirectURL`, read only while `modules.mcp` runs |
| `gateway.packs.resolve`, `gateway.packs.store` | none: the chart always pins packs, and `gateway.packs.org` is required. A vessel spawned while `store` was off keeps its old pin until **Restart pod** |
| `gateway.snapshots.*` | the module that reads them, through `modules.<id>.env` and its `volumes`/`volumeMounts` |
| `db.*` | none: core no longer mounts shared database credentials on vessels; put them in the org env Secret (`orgEnv.secretName`) or a module's chart. `db.secretStore` is `secrets.secretStore` |
| `gateway.blob.*`, `gateway.s3.*` | `storage.*`, `storage.s3.*` |
| `gateway.dump.*`, `gateway.transcripts.*` | `modules.dump.*`, `modules.transcripts.*` |
| `gateway.ingress.*`, `envoyGateway.*` | `ingress.{enabled,host}`, `ingress.envoy.*` |
| `gateway.admins`, `gateway.oidc.roleMap` | `gateway.authz.admins`; `roleMap` as below |
| `gateway.authz.roleMap` | a PoseidonRoleBinding with a Group subject per mapped group, `roleRef` the role it mapped to |
| `gateway.authz.defaultRole` | none: grant roles with a PoseidonRoleBinding (a Group or User subject) |
| `gateway.oidc.cookieDomain` | none: the session cookie is host-only |
| `gateway.github.*`, `credentials.githubToken`, `credentials.externalSecret.githubTokenRemoteKey` | the github module: `modules.github.env`/`envFrom`, and `vcs.*` |
| `gateway.cli.githubLogins`, `vcs.logins`, `vcs.provider`, `gateway.authz.recognizedUsers`, `gateway.requireRecognizedUser` | none: people link their accounts in Settings › You |
| `vcs.org`, `vcs.orgs` | `vcs.defaultNamespace`, `vcs.allowedNamespaces` |
| `ingress.envoy.tcp.*` | `vessel.tcp.{domain,from}`: vessels answer on their own address, so the port pool and its Envoy are gone. Withdraw TCP exposures first, set `vessel.tcp` once this release runs, then publish them again |
| `vesselSsh.*` | none: reach a host through its own per-person access |
| `vessel.kubeContexts` | none: run the same `gcloud container clusters get-credentials` steps from an org image script in `/opt/org/init.d/`, which runs after the org env Secret and the CA bundle load; pass the list through `vessel.extraEnv`. `sessions.networkPolicy.blockMetadataServer: false` is still what lets gcloud reach Workload Identity |
| `modules.write-runs.credentials.gcsWrite.buckets` | `modules.write-runs.env`: `{name: POSEIDON_RUN_GCS_WRITE_BUCKETS, value: "<bucket>=<service account>,…"}` |
| `vessel.dind.gvisor.{nodeSelector,tolerations}` | `vessel.nodeSelector`/`tolerations`: `vessel.dind.mode` now picks only the runtime, so under `gvisor` point the vessel pool at a sandbox pool |
| `vessel.machineProfiles.<name>.gvisor.*`, `vessel.machineProfiles.<name>.allowPrivileged` | the profile's own `nodeSelector`/`tolerations`, a sandbox pool under `vessel.dind.mode: gvisor`; a profile no longer runs privileged under `gvisor` |
| `gateway.<feature>.*` and other per-feature top-level blocks | `modules.<id>.*`, rendered by the chart that ships the module |

The gateway and operator Deployments name the module ConfigMaps they load in `configmap.reloader.stakater.com/reload`,
so where Stakater Reloader runs a changed one rolls them; run it with `reloadOnCreate` so a ConfigMap
created after the pods started rolls them too. To restart on Secret changes too, set
`gateway.annotations` and `operator.annotations` to `{reloader.stakater.com/auto: "true"}`.

Removed in v0.2.0, none of it a key the schema refuses:

- **The gateway no longer loads the ConfigMap `poseidon-module-<id>`** on its own, and no longer names it for Reloader. A chart
  that still renders one: name each setting's Helm key in the manifest (`Setting.Helm`, `Setting.SecretRef`) and ship
  `helm/module-settings.yaml`, or name the ConfigMap in the module's `envFrom` (`hooks.yaml`).
- **`poseidon-build` hands a source's chart only the core keys its `helm/core-keys.yaml` lists.** The fixed list every
  source used to get is gone: list each core value the chart's templates read.
- **`claude.Options{Draw}` and `claude.NewWith`** are gone: offer a `tokendrawapi.Drawer` (`pkg/tokendrawapi`) from the module that
  picks the token, and compile in `claude.New()`.
- **Claude's harness left the platform image** for the claude module's own, `poseidon-core-module-claude`, which every vessel mounts
  while `modules.claude` is on. Before the upgrade:
  - Point `images.modules.repository` at a registry that holds it: `ghcr.io/rapidataai/poseidon-core-module-{id}` or your mirror,
    at the platform's tag (`images.platform.tag`, else `global.imageTag`). `poseidon-build` copies it there by itself, with an account that can read the new package.
  - Never upgrade with `--reuse-values`: the operator mounts the image because the chart's own defaults set
    `modules.claude.vesselImage`, and a Claude vessel that wakes without it fails to boot.
  - A bake file or Dockerfile over core's `images/composite.Dockerfile` needs the named context `module-claude`
    (`gateway/modules/claude/image/Dockerfile`).

  Running Claude vessels are untouched, and a sleeping one wakes on the new layout. One pinned to an older platform
  (`poseidon.codes/pin-platform`) keeps using that platform's copy, except a vessel with dind under
  `vessel.dind.mode: gvisor`, which has never started a new pod on an older platform. With `modules.claude` off, a Claude vessel no longer boots; the platform's copy used to let it.
- **A deployment's `--build-context harnesses=` directory can no longer add files to core's `claude` directory.** Ship
  them in a module. A platform build takes such a directory without a word, and every vessel then fails to boot while `modules.claude` is on.
- **A module that uses a host seam its `Manifest.Seams` does not list fails its tests** on `moduletest` and `servertest`. The running
  gateway still only logs it.

Defaults that changed without a key moving:

- **An empty write-run scope list refuses every scope.** `mongo:write` with `POSEIDON_RUN_MONGO_WRITE_DBS` unset or empty used
  to accept any database and is now unavailable: name the databases under `modules.write-runs.credentials.capabilities[].scopes`.

- **`modules.compiled`** lists every module id the deployment's images compile in: core's by default, and
  poseidon-build's generated values list core's plus every selected module. A `modules.<id>` it does not list fails the
  render with `no module of this deployment has that id`: fix the typo, or drop the block of a module no image carries.

- **Roles come only from PoseidonRoleBindings and `gateway.authz.admins`.** Nobody holds a role by default, and an
  `admin`, `member` or `viewer` stored on a person (granted on the old Members page, by `roleMap` or by an earlier `admins`) grants
  nothing. Bind those people, or their IdP group, before upgrading, or they see the no-access page.

- **`modules.requires`** (generated) fails the render when an enabled module's requirement is off, which the gateway used to
  answer by switching the module off. Enable the module the message names.

- **Env entries are closed and unique**: a misspelt key (`vale`) in an `env` or `envFrom` entry of a module, `gateway.extraEnv`,
  `gateway.extraInitContainers` or `vessel.extraEnv` fails the render, and an `envFrom` entry names exactly one of `configMapRef` and `secretRef`. So does a variable set
  twice in the env of the vessels or of any gateway, init or operator container, of which Kubernetes kept the last. Remove the one you
  do not want.

- **A malformed module variable fails its module** at start, with the modules that require it, where it used to fall back to the
  default: `POSEIDON_EXTERNAL_PR_SYNC_INTERVAL: "5"` (no unit) now switches the github module off. The gateway logs the variable.

- **`global.requireChartTag`** also compares the operator's and platform's effective tags with the chart's release: drop an older
  `global.imageTag` or per-image tag.

- **`imagePullSecret.secretName`** reaches vessel and run pods only while `imagePullSecret.enabled`. For a pull Secret you
  create yourself, set `imagePullSecret.enabled: true` and `imagePullSecret.createSecret: false`, which wires it and renders
  no ExternalSecret.
- **`ingress.clusterIssuer`** defaults to `letsencrypt-prod` (was `letsencrypt`), and an empty
  `ingress.external.clusterIssuer` (the new default) uses it. Relying on the old default, set `ingress.clusterIssuer: letsencrypt`.
- **`vessel.dind.mtu`** `0` means 1400. On GKE set `1460` to keep the full pod MTU.
- **`global.imageTag`** empty uses the chart's `appVersion`, the release tag of a published chart.
- **Renovate triage** is opt-in: set `POSEIDON_RENOVATE_TRIAGE_ENABLED=true` in `modules.github.env` to keep it
  (`POSEIDON_RENOVATE_TRIAGE_DISABLED` is gone).
- **The gateway refuses to start without auth.** With neither `gateway.oidc` nor `gateway.localAuth` on, set
  `POSEIDON_AUTH_DISABLED=true` in `gateway.extraEnv`, and only where nobody untrusted reaches it.
- **The vessel's cli-env snapshot** now lives only in memory. A vessel deletes `/data/.poseidon-cli-env` when it
  next boots on a new platform image; until then, and in disk snapshots taken earlier, the file still holds the env's secrets.
- **`postgresql.image`** is `postgres:17`. A database created on `pgvector/pgvector` before the migration
  baseline may hold the `vector` extension, which plain Postgres cannot load: run `DROP EXTENSION IF EXISTS vector;`
  before upgrading, or keep `postgresql.image` on `pgvector/pgvector:pg17`.

A module's `volumes` now admit only a `name` and exactly one of `secret`, `configMap`, `projected` and
`emptyDir`: a hostPath, CSI or other source under `modules.<id>.volumes` fails the schema. Mount one through
`gateway.extraVolumes` if a deployment really needs it.
