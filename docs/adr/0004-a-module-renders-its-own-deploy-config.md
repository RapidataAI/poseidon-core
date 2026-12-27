# A module renders its own deploy config

Each module integration's Helm config sat under `gateway.*`, rendered by core's chart and gated on
`modules.<id>.enabled`, because a `modules.<id>` block held only `enabled`. Three things followed:

- **Core's chart names modules it does not ship.** Keys for out-of-tree modules (an app host, a chat
  platform, a release manager and others), with their Secrets, ingress paths, RBAC and a CRD, sit in
  `helm/poseidon/`. The Go and TypeScript boundary tests never see Helm, so nothing stops the next one.
- **One module's config is spread over several unrelated keys.** A module that connects vessels to an
  org's own services writes its environment list five times: `gateway.extraEnv`, `vessel.extraEnv`, two
  database-proxy connect blocks and `vessel.connectors`. A comment asks the reader to keep them in step.
- **A key no template reads renders as nothing.** The schema is open (`additionalProperties: true`), so a
  deployment can keep a key for weeks after its code is gone.

## Decision

**A module's deploy config lives under `modules.<id>`, and the chart that ships the module renders it.**
Core's chart renders core and core's own modules. An out-of-tree module repository (a shared one or
an org's own) ships a chart of its own, released with the same tag and fed the same values file.

- **Core's chart gives every enabled module the same hooks and names none of them.** Gateway container:
  `env`, `envFrom`, `volumes`, `volumeMounts`. Every vessel: `vessel.env`, merged into
  `POSEIDON_VESSEL_EXTRA_ENV`. Write runs: `connectors`, in today's `vessel.connectors` shape (the
  operator mounts each one's ConfigMap into the vessel and the runner). A disabled module's hooks
  render nothing.
- **Everything else is an object in the module's own chart**, gated on `modules.<id>.enabled`: Secrets,
  ExternalSecrets, ConfigMaps, RBAC, CRDs, namespaces and its own ingress routes. When the gateway
  consumes one of these objects, the hook that references it is derived from the module's own keys: the module
  ships `hooks.yaml`, a Helm template that `poseidon-build` copies into `modules.<id>.hooksTemplate`, and core's
  chart renders it against the same values and checks it against the hook schema. The charts render
  independently from one values file, so a sibling chart cannot set core's hooks itself.
- **Each fact is written once.** A value two surfaces need, such as an environment list or a server
  address, is written once under `modules.<id>`, and the module's chart and its `hooks.yaml` derive every
  surface from it. A hook key is rendered or written by hand, never both.
- **The schema is closed.** Core's `values.schema.json` sets `additionalProperties: false` everywhere
  except inside `modules.<id>`, and a module's chart closes its own block. A key no chart reads fails
  `helm template`, and so fails the deployment repo's render check.
- **Core's own modules follow the same rule:** `gateway.dump`, `gateway.transcripts` and
  `gateway.mcpOAuth*` move under `modules.dump`, `modules.transcripts` and `modules.mcp`.

### Worked example: a module that connects vessels to an org's services

One map, `modules.<id>.environments.<env>`, holds the issuer, the API, a second service's
token audience and URL, and two databases' token resources and addresses. From it the module's chart
renders the gateway ConfigMap that `envFrom` loads and the two database-proxy connect ConfigMaps, and its
`hooks.yaml` ranges over the same map for the hooks (the environment list as `vessel.env`, the `connectors`, the
projected identity-token `volumes`), so they cannot disagree with it.

The database proxies need no special treatment. They are simply the module's vessel and runner
surfaces, and today they sit under `vessel.*` only because that was the only hook there was.

## Slices

1. **Core hooks.** Add `volumes`, `volumeMounts`, `vessel.env` and `connectors` per module, and close
   the schema.
2. **Out-of-tree modules**, one cutover per chart. Each slice removes its keys from core's chart.
3. **Core's own modules** (dump, transcripts, mcp).

Each cutover moves a module's keys and drops the old ones in the same release. Nothing reads both shapes.

Status: all slices are done. Core's schema names its own modules, and every chart inlines the hook
schemas `hack/gen-module-schema` prints. Hooks derive from each module's own config through `hooks.yaml` (ADR 0006,
amendment).

## Amendment: a setting names its key

A plain value needed three hand-written places: the module's Go default, its chart's `values.yaml` and a template mapping one to
the other. `Manifest.Settings` now also names the key (`Setting.Helm`) or the Secret (`SecretRef`), and core's chart renders it from a
generated list the build carries. The module's chart keeps its own objects and `hooks.yaml` what must be computed.

Write runs are split the same way. How a run executes is core's: `vessel.runner.*`, the runner sidecar, run pods and
`status.pendingRuns` stay where they are. What a run may do is the `write-runs` module's, under `modules.write-runs`
(docs/design/write-access.md).
