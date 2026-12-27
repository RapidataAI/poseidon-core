# Write-run providers and generic access grants

This note documents the provider boundary (`pkg/writerunsapi`), the structured `AccessGrant` envelope (`pkg/runspec`), and the rollout/rollback contract for `gateway/modules/write-runs`. Read [write-access.md](write-access.md) first for the approval loop itself.

## Why this boundary exists

Core write-runs owns the approval loop: hash pinning, review UX, budget/TTL enforcement, claim handoff, and audit logging. It does **not** own vendor database schemas, proxy wire formats, or cloud-specific token minting.

- **Core registry (`pkg/writerunsapi`)** owns only `noop` (`CapNoop`), the `Provider` interface, `BaseProvider`, `StaticProvider`, and vendor-neutral credential directory auditing.
- **Default module (`gateway/modules/write-runs`)** registers `pkg/writerunsapi/providers/k8s` (`k8s:rollout`) by default.
- **Optional provider packages (`pkg/writerunsapi/providers/`)** package `gcs` (`gcs:write`), `mongo` (`mongo:write`), and `rabbitmq` (`rabbitmq:write`) as registrations; `all.Core()` adds `gcs` and `rabbitmq`, which answer "unavailable" until configured, and `mongo` is opt-in.

## `AccessGrant` envelope and canonical JSON

Capabilities that authorize sub-resource access (tables, buckets, queues, API objects) attach structured `AccessGrant` rows (`pkg/runspec/access.go`) to a proposal:

```json
{
  "kind": "postgres",
  "spec": {"actions":["modify","read"],"identifier":"main/orders/public/jobs"},
  "meta": {"estimatedRows":1204311}
}
```

- **`kind`**: provider-owned grant type (`^[a-z0-9][a-z0-9:._-]{0,63}$`, checked by `runspec.ValidateGrantKind`). Each kind is declared on `Definition.GrantKinds` and claimed exclusively by one registered `Provider`.
- **`spec`**: canonical JSON describing the authorized scope. Covered by `sha256` (`runspec.ApprovalHash`).
- **`meta`**: optional server-populated advisory data (e.g. row counts from `Provider.Estimate`). Never hashed, rejected if supplied by the proposing agent, and stripped before `/runner/claim` hands the payload to the runner.

Hard limits enforced at propose and claim: at most `MaxAccessGrants` (64) rows, `MaxAccessGrantBytes` (64 KiB) total `len(Kind) + len(Spec)` bytes across all grants, `MaxAccessGrantDepth` (32) nesting depth, and `MaxAccessGrantMetaBytes` (64 KiB) total `meta` bytes.

### Canonicalization rules (Go UTF-8, not RFC 8785)

`runspec.CanonicalJSON` produces deterministic UTF-8 JSON bytes shared by gateway and runner:

- Valid UTF-8 only; NUL bytes (`\x00`) and unpaired UTF-16 surrogate escapes (`\uD800`–`\uDFFF`) are rejected.
- Object keys are sorted in **Go UTF-8 byte order** (`slices.Sort`, **not** RFC 8785 UTF-16 code-unit order); duplicate keys at any depth are rejected.
- Nesting depth is capped at 32.
- Numbers are parsed losslessly as decimal (`maxNumberDigits = 100`, normalized scientific exponent in `[-1000, 1000]`) and normalized without float64 precision loss.
- String escaping is toolchain-independent (`"`, `\`, `\b`, `\f`, `\n`, `\r`, `\t`, control chars `< 0x20` as lowercase `\u00xx`); HTML characters (`<`, `>`, `&`) are **not** escaped (`MarshalNoEscape` / `EncodeNoEscape` with `SetEscapeHTML(false)`).

### Hash and byte-preservation contract

`runspec.ApprovalHash(script, args, grants)` computes the SHA-256 over the script, optional args, and—when `len(grants) > 0`—a domain-separated `"\ngrants\n"` section hashing each grant's `kind` and exact `spec` bytes. It fails closed if any `spec` differs from `CanonicalJSON(spec)`.

To keep those exact bytes intact from propose through runner verification (`runspec.VerifyClaimHash`):

1. Postgres stores `write_runs.agent_runs.access_grants` as `json` (never `jsonb`, which reorders keys and reformats numbers).
2. `Store.Propose` and `/runner/claim` serialize grants with `SetEscapeHTML(false)` (`MarshalNoEscape` / `EncodeNoEscape`).
3. `Store` guards `access_grants` and `database_access` against `UPDATE` in `runs/queries_test.go`.

## `writerunsapi.Provider` contract

A deployment registers providers either through `writeruns.New(writeruns.WithProvider(factory, settings...), ...)` (the variables the factory reads, exported by the provider package as `Settings`) or during another module's `Provision` via `writerunsapi.Use(h.Services())`:

```go
type Provider interface {
    Catalog() []ProviderCapability
    ValidateFor(ctx context.Context, owner moduleapi.Person, refs []Ref) error
    ValidateAccess(ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant) ([]runspec.AccessGrant, error)
    Estimate(ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant)
    AccessSummary(refs []Ref, grants []runspec.AccessGrant) string
    RenderAccess(refs []Ref, grant runspec.AccessGrant) (view AccessGrantView, ok bool)
    Resolve(ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant) (Resolved, error)
    Audit(log *slog.Logger)
}
```

Key invariants enforced by `Registry`:

- **Registration**: capability names and `GrantKinds` are validated; capability slug collisions (`:` → `-`) and cross-provider `GrantKinds` collisions are refused. `Registry.ValidateFor` is the single validation entrypoint.
- **Ownership & default-deny**: `ValidateAccess` and `Resolve` require that a capability declaring each grant's `kind` is present in `refs`; unregistered or unowned grants fail closed.
- **`ValidateAccess` idempotency**: `ValidateAccess` runs at propose time and again at approve time (including after capability narrowing). Providers must validate scope coverage against `refs` and be **idempotent** on already-canonicalized grants—if re-validation at approve time changes the canonical grant hash, approval is refused (`422`).
- **`Estimate` isolation**: `Registry.Estimate` deep-copies grants before calling each provider and copies back only `Meta` (enforcing `MaxAccessGrantMetaBytes`), so estimation can never mutate hashed `Spec` bytes.
- **`RenderAccess` 1:1 presentation**: returns one `AccessGrantView` (`kind`, `action`, `target`, `severity` in `read|write|destructive`, optional metric header/value/title, optional footnote). Returning `ok == false` produces a high-visibility `destructive` generic fallback view showing the raw canonical JSON so no grant is ever hidden from a reviewer.

### Helpers and built-in optional providers

- **`writerunsapi.BaseProvider`**: embeds no-op defaults for providers without structured grants.
- **`writerunsapi.NewStaticProvider(getenv, defs...)`**: implements live disk probing under `POSEIDON_RUN_CREDENTIALS_DIR`, `ScopeAllowlistEnv` checking in `ValidateFor`/`Resolve`, passthrough reads when `EnvKeys` is empty, and `Audit`.
- **Optional packages (`pkg/writerunsapi/providers/`)**:
  - `k8s.New` — `k8s:rollout` (registered by default in `writeruns.New()`; **do not** pass `WithProvider(k8s.New)` again or registration fails on duplicate capability name).
  - `gcs.New` — `gcs:write` (GCP service-account impersonation + Credential Access Boundary).
  - `mongo.New` — `mongo:write`.
  - `rabbitmq.New` — `rabbitmq:write`.

Deployment-specific providers (for example in an out-of-tree module repository) register alongside these via `writeruns.WithProvider(...)` or `writerunsapi.Use(h.Services())`.

### Porting an existing provider

To port a provider that previously validated `[]runspec.DatabaseAccess`:

1. Declare every accepted grant `kind` on the owning capability's `Definition.GrantKinds` (exclusive per provider; `BaseProvider.ValidateAccess` fails closed on non-empty grants so any provider with `GrantKinds` must implement `ValidateAccess`).
2. Update `ValidateAccess` from returning `(accepted, rest, err)` to returning `(grants, err)` over only the provider's own grants, canonicalizing each `Spec` and verifying idempotency on already-canonical input.
3. Implement `RenderAccess(refs, grant) (AccessGrantView, bool)` so reviewers see structured actions, targets, severities, optional metrics, and footnotes.

## Wiring optional providers

A deployment adds a provider in one of these ways:

- **`all.Core()`** already has `gcs:write` and `rabbitmq:write`: configure them, no code needed. A module that registers its own provider of either replaces core's.
- **Deployment module:** in a deployment module's `Provision(ctx, h)`, look up the registry with `reg, ok := writerunsapi.Use(h.Services())` and call `reg.Register("<module id>", mongo.New(h.Getenv))`.
- **Custom module list:** to add `mongo`, replace the write-runs module in the gateway's module list with `writeruns.New(writeruns.WithProvider(gcs.New, gcs.Settings...), writeruns.WithProvider(mongo.New, mongo.Settings...), writeruns.WithProvider(rabbitmq.New))`.
