# Write access for Poseidon

An approval-gated way for a vessel to execute the shell script it just wrote — in
its own pod, against its own PVC, with credentials that only exist for the
duration of one human-approved run.

Status: **Implemented** (sidecar + run-pod modes, pluggable `writerunsapi.Provider` and structured `accessGrants`).

## The problem

A vessel can find anything and change nothing. It reads configured datastores
and the cluster read-only; it can diagnose an incident down to the offending
record. Then it stops, because every credential in the pod is read-only and the
only write path it has is git.

Git is the right path for anything that can be code, and that is not what hurts.
What hurts is the residue — one-shot, non-committable operations: replaying a
dead-letter queue, re-running the runs that failed during a deploy window,
repairing documents a bad migration mangled, restarting a wedged deployment,
backfilling a column before a dbt model's first run.

Today each ends the same way: the agent produces a correct script, the human
copies it out, runs it on their laptop with their own credentials, and pastes the
output back. The agent did the thinking and the human did the typing — with the
human's full personal authority, no review of the script by anyone but the person
running it, and no audit record anywhere.

**Note the inversion.** The status quo is not safer than what this implements; it
is less auditable. An agent-written script executed by a tired human at 02:00 with
admin credentials is exactly the operation we would most like to have reviewed,
hash-pinned, and logged.

## What actually gates a vessel

Worth being precise, because it decides where the gate has to live. Inside the pod
there is no tool-permission gate: `vessel/entrypoint.sh` runs the harness with
permissions bypassed, so every Bash call is auto-approved. What stops a write is
that the credential in the environment cannot perform one.

So the design constraint falls out directly: **a credential handed to the agent
container is ambient and permanent for the life of the pod.** There is no in-pod
check the model cannot walk around, and adding one would be theatre. Any real gate
must be enforced somewhere the agent's shell does not reach — which means the
credential must not be in the agent's container at all.

This is deliberately a **fourth instance** of a pattern the gateway already runs
rather than a new idea: `/agent/spawn` parks a decomposition for approval, a PR
opens as a draft for the requester to flip, `/agent/question` intercepts
AskUserQuestion and answers it from the dashboard. In all of them the agent
proposes, the gateway holds authority, and a human commits.

## Design: a runner sidecar the agent can ask, but cannot become

One container is added to the vessel pod. The runner shares the session PVC at the
same `/data` path (the pattern the dind sidecar already uses), holds no database
credentials at rest, and does exactly one thing: fetch an approved script from the
gateway, execute it, stream the result back.

```
VESSEL POD                                    GATEWAY
┌───────────────────────────┐                 ┌──────────────────────────┐
│ agent                     │  propose/start  │ run proposals + grants   │
│  read-only prod creds     │ ──────────────► │ capability → secret map  │
│  POSEIDON_AUTH_TOKEN      │                 │ mints per-run bundles    │
│  ✗ no write credential    │                 │ immutable audit log      │
├───────────────────────────┤                 │                          │
│ runner                    │  claim → script │ WRITE SECRETS MOUNTED    │
│  poseidon-runner SA token │ ◄────────────── │ HERE ONLY, never in a pod│
│  no creds at rest         │  + per-run env  └──────────┬───────────────┘
├───────────────────────────┤                            │ approve/reject
│ /data — session PVC       │                       ┌────┴────┐
│  clones · the script      │                       │  human  │
└───────────────────────────┘                       └─────────┘
```

Three properties do the work:

1. **Separate tokens.** The agent's `POSEIDON_AUTH_TOKEN` can propose a run and
   read its status; it cannot retrieve a credential bundle. That requires the
   runner's token: a projected ServiceAccount token with the audience
   `poseidon-runner` and a 10-minute lifetime, which `runner_sidecar.go` mounts into
   the runner container alone (`runspec.RunnerTokenFile`). The kubelet replaces the
   file before it expires, and the runner reads it on every request. The gateway
   (`runnerapi.Authenticator`) sends each bearer to a TokenReview for that audience
   and accepts it only when it is authenticated, names the `poseidon-agent`
   ServiceAccount of the sessions namespace, and is bound to the pod that
   `X-Poseidon-Vessel` names. The API server refuses a pod-bound token once its pod
   is deleted (after up to 10 seconds, for which it caches a successful review), so the
   token the kubelet writes works only while its pod exists and for at most 10 minutes
   after it was issued. Node root can do better; see Residual risk — dind.

   The agent's own Kubernetes token belongs to the same ServiceAccount and the same
   pod, but its audience is the API server, so the review refuses it. The
   ServiceAccount has no `create serviceaccounts/token` and cannot create pods, so
   the agent cannot mint a `poseidon-runner` token. An approved script runs in the
   runner's container and can read the token file; the reviewer reading the script
   is the control there. Presenting an agent token to `/runner/*` fails — covered by
   `TestRunnersAuthenticateOnlyTheRunnerToken` and, through the module's mount,
   `TestRunnerSurfaceRefusesTheAgentToken`.
2. **Server-side authority.** Approval state lives in the gateway's Postgres and
   is written only by an authenticated human over the OIDC-protected dashboard API.
3. **Content addressing.** A grant references `sha256(script ‖ args)`. The runner
   re-hashes what the gateway hands it and refuses on mismatch, so a post-approval
   edit in the PVC yields a refusal, not a run.

A script trusts the same private CAs as the agent shell, from sources the agent cannot
write: the session-tls `ca.crt` and only the `orgEnv.caCertKeys` keys of the org-env Secret
(`POSEIDON_CA_CERT_*`), each projected read-only into the runner alone (`runner_sidecar.go`).
`stageCABundle` (`cmd/poseidon-runner`) builds each run's bundle from them, never from the PVC's
`.poseidon-ca-bundle.crt`: a CA the agent planted there would let it intercept an approved run.

The runner reaches `/runner/*` over the gateway's in-cluster Service, in plaintext. Helm
`vessel.runner.gatewayURL` points it at the gateway's https ingress instead, whose certificate
must come from `vessel.sessionCertIssuer`: the runner then trusts the session CA alone, and a pod
that mounts none keeps the Service. The runner waits for that CA at boot (`gatewayCAWait`), since
cert-manager may issue it after the pod starts, and reads it again after a failed verification.

### Operator-dispatched, and the claim is consuming

Dispatch is **deterministic**: a start appends the run id to
`Vessel.Status.PendingRuns` and stamps the wake signal, and the operator — the
same component that delivers prompts — drains that queue by nudging the runner
sidecar (`SIGUSR1` to its PID 1), which then claims once. The runner also claims
once at boot, covering a dispatch its container wasn't up to hear.

Why the runner is nudged rather than called:

- **The runner still has no inbound port and only ever dials out.** A listener
  would be reachable from the agent's container over the pod's shared loopback —
  new attack surface on the one process that holds live write credentials. (A run
  granted a database connector token is the exception: its connector listens on loopback,
  with no client auth, until the run ends.) The
  nudge is a payload-less signal ("ask the gateway now"); the script and
  credentials still arrive over the runner-token-authenticated claim, and a
  forged nudge is impossible (the agent cannot reach the runner's container) and
  would be harmless anyway.
- **"Run it" from the session and "Approve & run" from the dashboard are still
  the same path**: both go through `runs.Decider.Start`, which is also where the
  dispatch is enqueued.

Two guarantees follow:

- **The claim is consuming** (`claimed_at`, stamped in the same atomic UPDATE
  that checks eligibility), which makes execution **at-most-once**: a run whose
  completion report never reaches the gateway is never claimed and executed again.
- **Dispatch itself is at-most-once**: the operator clears `PendingRuns` in one
  status patch *before* the nudge (the `drainSessionKills` pattern, deliberately
  not `drainPromptQueue`'s verified at-least-once). A dispatch lost to a crash
  is a run the boot-time claim or the sweeper recovers — never a script that
  might run twice.
- **A slept vessel now works**: the dispatch enqueue stamps `LastActivityTime`
  and a non-empty run queue is a standing wake signal, so a dashboard
  "Approve & run" against a sleeping pod wakes it instead of silently waiting
  for the sweeper to fail the run.

### Run pods (`vessel.runner.mode: pod`)

A runner beside the agent shares its pod's network and, under privileged dind, its node root, so
the next run's credentials are one step from a compromised agent. In `pod` mode no vessel pod gets
the sidecar: `Decider.Start` records `write_runs.agent_runs.pod_name` (`run-<id>-<pod_attempt>`: every start, a re-run or one after a refund, is a new pod name) in
the same UPDATE that starts the run, where the unique index `agent_runs_one_running_per_vessel` keeps
one execution per disk, and `k8sRunPodLauncher` creates that pod in the sessions namespace as SA
`poseidon-run`: the deployment's current org and platform images (a vessel's pinned platform may
predate `--run`, so a vessel on another org's image gets no run pod), its session disk at `/data`,
the `poseidon-runner` token audience. Beside a live vessel pod it takes that pod's node (required
affinity: the disk is ReadWriteOnce), tolerations and runtime class; for a sleeping vessel,
`vessel.runner.pod.*` on top of the vessel pool (under `vessel.dind.mode: gvisor`, with runtime class
`gvisor`), and the operator holds the vessel's pod back until
the run pod is finished. A sleeping vessel whose disk is not on `vessel.storage.storageClass` (a GPU
session) gets no run pod until it is awake: that pool cannot attach its disk.
`poseidon-runner --run <id>` claims that run, executes, reports and exits. A pod that cannot be
created fails the run (503).

`/runner/*` tells the callers apart by `X-Poseidon-Vessel`: a run pod sends none, and its token must
be of `poseidon-run`, bound to the pod the run recorded (`pod_name IS NOT DISTINCT FROM` in the claim),
and name that run. A vessel's runner token gets 401 on claim in `pod` mode, while its reports for runs
it claimed before the switch still land; a run started for a sidecar and never claimed is failed at
the next sweep and given back its unit. A start that cannot place its pod is refused before it spends
a unit, and one whose pod cannot be created is given back. The module's `run-pods` worker fails a run
whose pod ended or vanished without a report, gives back one whose pod found no node within 3 minutes,
or got a node but started no container within 5 (a pending run pod holds its vessel's wake), and
deletes the run pods that are over; a disk still attached to another node gives each attempt back the
same way until the vessel is slept or woken. A pinned run pod tolerates its node's NoSchedule taints,
which also covers a cordoned node: a run may start on a node being drained and be evicted mid-script,
accepted because the pod is pinned to the vessel's own node. Back in
`sidecar` mode, a start is refused while the vessel's live pod has no runner (it was created in pod
mode): sleep and wake the vessel.

Activate in stages, which an upgrade from a release whose chart defaulted to `sidecar` needs too:
deploy the new release with `sidecar` set explicitly, wait until every older gateway
and operator replica is gone, and only then set `pod`; an older gateway answers a run pod's claim with
401. In `pod` mode, run-pod labels (`vessel.runner.pod.labels`), run-ID label key (`runLabelKey`, Go
default `poseidon/run`; `runspec.RunVesselLabel` stays on the `poseidon.codes` CRD group because
the operator's `runPodHoldsDisk` selects on it), pull secrets (`imagePullSecrets`), and sandbox
stripping classes (`sandboxRuntimeClasses`) are supplied by the chart with zero vendor defaults in Go
core; always deploy the updated chart with or before the new gateway image (`POSEIDON_RUN_POD_CONFIG_VERSION=2`
is verified before `/health` binds, stalling the rollout on healthy replicas if a mismatched gateway boots).
Roll back the gateway image before or together with the chart.
Drain running runs before switching back to `sidecar`; the run pods it leaves are then deleted by
hand: `kubectl delete pod -n <sessions ns> -l app.kubernetes.io/name=poseidon-run
--field-selector=status.phase!=Running`. A vessel waking while a run is approved
can still end up beside a run pod on another node (the operator's cached check and the launcher's
vessel-pod read race); the claim window sweeps it. The gateway Role can create pods in the sessions
namespace, and nothing but code review stops a gateway module from creating one that mounts a Secret
there; the fix is an admission policy limiting gateway-created pods to SA `poseidon-run` with no
Secret volumes.

## Run lifecycle

```
proposed ──human approves──► approved ──"run it"/auto──► running ──exit 0──► succeeded
   │                            │                          └──exit≠0/stalled──► failed
   │                            │                                   │
   └──reject+reason──► rejected └──TTL/budget spent──► expired  re-run while
                                                                runsUsed < maxRuns
```

Any edit to the script or its args produces a new hash and therefore a **new
proposed run** — approval never carries across a content change. The proposing session
retires the old one itself with `/agent/run/withdraw` (`proposed` or `approved` → `withdrawn`,
never while running), so a stale card does not sit beside its replacement.

`agent_runs` is the authority. The atomic `StartAgentRun` statement checks status,
TTL and budget *in the same UPDATE that spends a unit*, so concurrent triggers
cannot both consume the last run
(`TestConcurrentStartsCannotOverspendIntegration`). The sweeper
(`runs.Decider.RunSweeper`) is a janitor, not a gate: it retires lapsed grants and
fails runs whose runner never reported, but a late sweep can never let a run
through. A run's `timeoutSeconds` bounds **silence, not runtime**: the runner
kills the script once it has printed nothing for that long (default 15 min, cap
60 min), so a backfill that keeps logging progress runs as long as it needs, up
to an absolute 8 h ceiling (`runspec.MaxRunSeconds`, the longest grant window).
While the script runs the runner heartbeats `/runner/report` every minute. The
gateway stamps that on the run (`heartbeat_at`) and on the Vessel
(`status.runHeartbeat`). The sweeper fails a heartbeating run only once the
heartbeats stop for 5 min — the runner or its pod is gone — and the operator
neither idle-sleeps nor marks safe-to-evict a vessel whose run heartbeat is
fresh, because the agent usually ended its turn after starting the run and
nothing else reads as live work. A runner that predates heartbeats still gets
`timeoutSeconds` as a wall clock counted from its **claim** (`claimed_at`), never
from the start: waking a slept pod can take many minutes. A started run no runner
claims within the sweeper's claim window (30 min) is failed without its script
ever having run.

### A corrected run shows what changed

`replaces` on a proposal names the ended run it corrects, from the same chat and author. The card shows how that run failed
(its output only to those who may read it) and what differs: capabilities, access grants, description, arguments, script. It
opens on the script's diff only for the person who approved the old bytes (`approvedByYou`); anyone else gets the whole
script, since a diff would hide what they never read. The approval still binds the new run's full hash.

### Why "approve once, then say run" is safe

Because approval binds to the hash, the phrase "run it" carries no authority of its
own — it is a trigger, not a permission. The worst an agent can do with an
unlimited supply of them is re-execute bytes a human already read, at most
`maxRuns` times, until the TTL expires. Default `1 run / 30 min`; an approver may
widen to a ceiling of `5 runs / 8 h`, clamped server-side.

## Capabilities

A capability is the unit of approval AND the unit of provisioning: each maps to one
narrowly-scoped identity, so approving a Mongo backfill cannot also confer the
ability to scale a deployment. Scope qualifiers (`mongo:write->orders`) are part
of the capability string and therefore part of the approval.

| Capability | Identity | Registration | Notes |
|---|---|---|---|
| `noop` | — (whatever ops mounts, by convention today's read-only bundle) | core built-in (default) | always grantable; writes nothing |
| `k8s:rollout` | SA `poseidon-runner` + narrow ClusterRole | default in `write-runs` (`pkg/writerunsapi/providers/k8s`, registered in `gateway/modules/write-runs/module.go`) | identity provisioned separately |
| `mongo:write-><db>` | readWrite user per named DB | opt-in (`writeruns.WithProvider`, `pkg/writerunsapi/providers/mongo`) | allowlist via `POSEIDON_RUN_MONGO_WRITE_DBS`; empty refuses every database |
| `rabbitmq:write` | publish user on named vhost | default (`all.Core()`, `pkg/writerunsapi/providers/rabbitmq`) | unavailable until its credential is mounted |
| `gcs:write-><bucket>[/<prefix>]` | bucket-level `roles/storage.objectUser` SA impersonated by the gateway and downscoped per claim | default (`all.Core()`, `pkg/writerunsapi/providers/gcs`) | allowlist via `POSEIDON_RUN_GCS_WRITE_BUCKETS` in `modules.write-runs.env` |
| Deployment-supplied providers | per provider | opt-in via `writerunsapi.Provider` | e.g. external APIs or database connectors registered by a deployment |
| `gcp:write`, bucket admin, destructive DDL | — | never | not representable — the strings do not parse |

Every run also carries its author's secrets as the session gets them, each replaced by its run value
where one is set (Settings › Secrets), and a capability's credential wins a name they share
(`Registry.carriedEnv`). Core builds `noop` directly, `write-runs` registers `k8s:rollout` and
`all.Core()` adds `gcs` and `rabbitmq`; `mongo` and any deployment-specific capabilities are opt-in
`writerunsapi.Provider` implementations (see [write-runs-providers.md](write-runs-providers.md)). A
capability whose credential is not mounted is `unavailable`: proposing it fails at
`/agent/run/propose` with a message naming what an operator still has to
provision, rather than failing at claim time after a human already approved.
With no capability provisioned, the write set is defined but inert.

A capability that names a scope variable (`Definition.ScopeAllowlistEnv`) refuses every scope while that variable is empty.

### What is core and what is the module

The primitives a run executes on are core: the runner sidecar and the run pods (`operator/`, `cmd/poseidon-runner`,
`pkg/podlayout`), the values `vessel.runner.*` and `vessel.connectors`, and the Vessel's `status.pendingRuns`. They know
how to run an approved script and hand it a token, not what may be approved. The `write-runs` module orchestrates them:
proposals, approvals, the capability registry, the queue and the `/runner` surface, with its credentials under
`modules.write-runs.*`. Another module could drive the same primitives, so a setting for how a run executes goes under
`vessel.runner`, and one for what a run may do under `modules.write-runs`.

### No DDL

A run creates no database object, not even an absent one. A database connector grants a run's token
only what its declared row actions map to (read, insert, update, delete), never DDL, and the run's
temporary user is dropped afterwards, so an object it created would outlive its owner. Schema changes
go through the repository's own migration flow, run by a person with a persistent database user.

Unavailability names its **cause**, because the three have nothing in common as
remedies: a credential file that is *absent* is the provisioning gap above; one
that is present but *unreadable* (EACCES) means the identity exists and the
projection is wrong — the mount's `defaultMode` against the gateway's `runAsUser`
/ `fsGroup`, which is a chart fix, not an ops one; one that is present but *blank*
points at the source secret. Only absence should send anyone to provision an
identity. The two broken-mount cases also `WARN` once at gateway boot
(`Registry.AuditCredentials`), since upstream reports `SecretSynced=True` either
way and nothing else looks at the files until the first propose.

**A minted capability carries no mounted credential.** Its token is minted per run from the run
author's own grant, narrowed to the approved scopes, by the module that owns that identity; its
design lives with that module.

**Capabilities with sub-resource grants declare `accessGrants`.** A provider-owned capability can require
structured `accessGrants` (`[{kind,spec}]`, with optional server-populated `meta`), validated and canonicalized
by its `writerunsapi.Provider` at propose and again at approve, rendered for reviewers via `RenderAccess`, and
covered by `runspec.ApprovalHash`, which the runner recomputes before executing. See
[write-runs-providers.md](write-runs-providers.md) for the provider contract and canonical JSON rules.

**`gcs:write` is minted by the gateway, not by the runner's Workload Identity.** The runner shares KSA
`poseidon-agent` with the agent in sidecar mode, and every run pod is `poseidon-run` whatever it was
approved for, so a binding on either would hand bucket writes to an unapproved agent or to every run.
Instead the gateway's own KSA (`poseidon/poseidon-gateway`) holds `roles/iam.serviceAccountTokenCreator`
on one service account per environment (`poseidon-run-gcs-write@<env project>`, provisioned by the deployment's infrastructure-as-code), which holds
bucket-level `roles/storage.objectUser` on that environment's configured buckets. At claim the
gateway impersonates it (one hour) and exchanges that token for one with a
Credential Access Boundary of exactly the approved buckets, each conditioned on its prefix for object
names and list prefixes (`gcs.Boundary` in `pkg/writerunsapi/providers/gcs`). When an account spans multiple buckets, impersonation alone would not
enforce `->bucket`; the boundary does. `POSEIDON_RUN_GCS_WRITE_BUCKETS` (`bucket=account,…`, set through
`modules.write-runs.env`) maps each grantable bucket to its account and is the allowlist: unset, the capability is unavailable, and a
run naming buckets of two accounts is refused. The run gets the token as `CLOUDSDK_AUTH_ACCESS_TOKEN`, which gcloud
uses ahead of the pod's own identity, and as `GCS_ACCESS_TOKEN` for curl; the runner needs no change. Nothing grants
`storage.buckets.*` or IAM, so creating or deleting a bucket, IAM, ACLs and lifecycle stay out of reach.

**Identity-unbounded capabilities.** Most capabilities are narrow because their
backing identity is narrow (for example, a database role without drop privileges
refuses a drop no matter what the script says). When a deployment wires a
third-party API whose only write credential is an admin account, what narrows a
run is the human approval of the exact hashed bytes rather than the identity
itself: the UI's `NeverDoes` text describes a ceiling the reviewer enforces, not
one the provider enforces. That security boundary holds **only** while the
write credential stays mounted on the gateway alone (selected per run, never at
rest in a vessel) and the vessel's own ambient read credential remains strictly
narrower (read-only). If a vessel's ambient credential ever carries write
privileges, the approval gate fences nothing.

**Provisioning contract.** Each capability declares the env keys a granted run
receives, named after the tool that consumes them (e.g. `MONGODB_URI`,
`RABBITMQ_URL`, `GCS_ACCESS_TOKEN`) so an approved script reads like the read-only one the agent
dry-ran. Those names are a hard contract with the provisioning side: the chart
mounts one Secret per capability at
`/etc/poseidon/run-credentials/<slug>/<KEY>`, **on the gateway only**. Enable a
capability by adding it to `modules.write-runs.credentials.capabilities` in the Poseidon values;
`values.yaml` documents the shape.

Minting is per-run *selection*, not cryptographic minting: the gateway reads only
the keys the grant names, fresh on every claim, and nothing is cached or mounted
in a vessel. A runner bug leaks at most the capabilities of the run in flight. True
per-run minting (TokenRequest for `k8s:rollout`) is Phase 2.

## API surface

| Endpoint | Caller | Auth | Purpose |
|---|---|---|---|
| `POST /agent/run/propose` | agent | vessel token | register script + capabilities + intent + dry-run (+ `accessGrants`, `replaces`) |
| `POST /agent/run/start` | agent | vessel token | trigger an approved run; 409 with a reason if not |
| `POST /agent/run/withdraw` | agent | vessel token | retire its own proposed or approved run, with a reason; 409 once it ran or was decided |
| `GET /agent/run/status` | agent | vessel token | status, exit code, budget, log path, output tail |
| `GET /agent/run/capabilities` | agent | vessel token | what this deployment can grant |
| `POST /runner/claim` | runner | **runner token** | the credential handoff: bytes + per-run env |
| `POST /runner/report` | runner | **runner token** | log chunks, then the exit code |
| `GET /api/runs` | human | OIDC | the audit feed, team-wide |
| `GET /api/runs/capabilities` | human | OIDC | capabilities grantable by this deployment |
| `GET /api/runs/{id}` | human | OIDC | the review view |
| `GET /api/runs/{id}/log` | human | OIDC, author or admin | output + trail |
| `POST /api/runs/{id}/approve` `…/start` | human | OIDC + authz, author or admin | create the grant / trigger |
| `POST /api/runs/{id}/reject` | human | OIDC, author or admin | decline |

The split that carries the security property: `/agent/*` is reachable by the model
and never returns a credential; `/runner/*` returns credentials and is not
reachable with a vessel token.

## Turning it on

- **The `write-runs` module** (Helm `modules.write-runs.enabled: true`, set in your
  deployment's values) is the switch. While it is on, its vessel-create hook sets `spec.runnerEnabled` on every
  Vessel the gateway creates (chat, GitHub, dashboard, CLI), so the paths cannot drift
  apart; the sidecar's presence grants nothing on its own. Switched off, its routes answer
  `module_disabled` and no new vessel gets the sidecar. A session created while it was
  off keeps no sidecar, and `/agent/run/propose` tells its agent to ask for a new session.
- **`modules.write-runs.credentials.capabilities`** lists which write identities exist here. Empty
  means only `noop` is grantable.

The module on with no capabilities configured is safe by construction: the only grantable capability writes nothing.

## Who may approve

`moduleapi.CapApproveRun` — member and up, like every core capability
(docs/design/authz.md), so a `viewer`, or anyone no binding names, is denied. On top of that, **only the run's author — the session's owner, whose
credentials it runs with — or someone holding `write-runs.decide-any` (admin by default) may approve it, start it from the dashboard, reject it
or read its output** (`Decider.AuthorOrAdmin`). An admin acts for the author: the run still
executes with the author's credentials, and the approval note and the agent's prompt name the
admin as approver. Start and claim re-check the approver (`Decider.RequireApprovedByAuthorOrAdmin`),
so a grant from someone since demoted from admin never runs; once the session is reassigned,
neither its agent's `/agent/run/start` nor its runner's claim may use the grant (the vessel's
owner must still be the author). Anyone else — a collaborator included — could otherwise prompt
someone's vessel to propose a write and approve it themselves, spending the owner's access; a
rejection reason reaches the author's session as the agent's next turn, and a run's output can
print what its credentials returned.

### Deciding from another module

The module also offers `write-runs.runs` (`writerunsapi.UseRuns`): `Get`/`List` read runs, `Approve` and
`Reject` decide for a person the calling module identified (`Users.ByIdentity`) through the same Decider
checks, plus maintenance and a required approval hash, and `OnTransition`, registered in Provision under the caller's module ID (dropped if that module fails to boot), hears
every committed status change after the commit, on its own goroutine. That is what a chat approval button,
a change-ticket sync or a compliance evidence feed builds on; there is no `Start`, since a grant is spent by
its agent or the dashboard.

`Gate`, also registered in Provision, is asked before every approval and every start (the dashboard's, the
agent's and "Approve & run"); an error, a panic or no answer within 10s refuses with 403 `gate`. It can only narrow who may act,
never widen past author-or-admin: a change freeze, an external policy engine, separation of duties
(refuse an approver who is the author), or holding approval until a change ticket is approved. A gateway
replica older than these hooks asks no gate and logs no audit line, so rely on either only once every replica runs it.

## Data model

Two tables live in the `write_runs` schema (`gateway/modules/write-runs/migrations/`). `write_runs.agent_runs` is append-mostly and the script body
is immutable once proposed — there is no UPDATE path for `script` / `args` /
`script_sha256`, which is the immutability invariant in code rather than in prose.

`agent_run_events` is the audit trail and the log. Its `seq` comes from a counter
on the parent row (`agent_runs.event_seq`) inside one CTE, because the runner pumps
stdout and stderr concurrently: a `SELECT max(seq)+1` would have both writers read
the same value and one insert would lose to the unique index — a silently dropped
line of the audit log. `TestLogStreamingIntegration` covers it.

The gateway-side copy is the audit record. The runner also mirrors output to
`/data/.poseidon/runs/<id>/out.log` so the agent reads it as an ordinary file, but
that copy lives somewhere the pod can rewrite; these rows do not. A failure before the
script starts (the claim's credentials, the run's pod) never reaches that file, so the
completion turn quotes the rows' tail and says the script never ran (`Ending`; the runner's
own setup failures report `setup`), and `/agent/run/status` returns the tail as `output`. Because the agent
controls that path, the runner opens it only as a regular file and through no symlink
(`openMirror`), and it creates every file it stages in its own tmpfs exclusively.
Both copies carry the output with every claim and connector env value of 4+ characters replaced by
`[masked]`, except the granted scopes (`POSEIDON_RUN_SCOPE_*`) reviewers must read (`secretMask`,
which holds back a chunk's tail so a value split across chunks is still caught). The script runs
in an empty per-run directory in the runner container's own `/tmp`, also its `HOME`, not the workspace:
a cwd or HOME the agent or an earlier run writes would let a planted `json.py`, `.gitconfig` or `.git/config` run
inside the approved script's own tools.

## Threat model

The adversary is a **confused agent, not an evil one**: a model that mis-reads a
schema, generalises a WHERE clause, or gets prompt-injected by data it read during
an investigation. That adversary is competent, has a full shell in its own
container, and will occasionally be confidently wrong.

Against it: the credential is not in the agent's container; the human sees the exact
bytes; the grant is bound to a hash and a capability set; everything is logged.

**Residual risk — dind.** Under `vessel.dind.mode: privileged`, vessels run a
privileged dind sidecar whose daemon on localhost:2375 has no auth and is handed to the
agent via `DOCKER_HOST`, so the agent's shell can become root on its node without a kernel
exploit. A prompt-injected agent is not bounded by the confused-agent model above, and from
there it reaches:

- **Its own pod's runner traffic.** A container on dind's host network shares the pod's
  network namespace with `NET_ADMIN`, so the runner's plaintext traffic to the gateway (the
  token, the claim's credentials) can be read off the wire. `vessel.runner.gatewayURL` moves
  it onto TLS, which stops that sniffing only: node root still reads the runner's
  token file and its memory.
- **Every co-tenant on its node.** Vessel nodes are shared across owners, and node root
  reads their runner token files and in-flight run bundles, and their personal credentials too.
- **More than one approved run.** Most capabilities hand out static identities that
  nothing revokes when the run finishes, so a captured bundle is standing write access
  until someone rotates it by hand.

`vessel.dind.mode: gvisor` closes the second (`docs/design/vessel-runtime.md`, Docker
isolation): the whole pod runs under gVisor (`runsc`, GKE Sandbox on GKE), so dind's root is root of the sandbox's own
kernel, and reaching the node, its co-tenants or the kubelet's credentials takes a gVisor
bug, and it is the default. Run pods (`vessel.runner.mode: pod`, also the default) close the
first: no runner shares the agent's sandbox or network.

The runner and dind stay co-resident: a vessel has to run integration tests and repairs
both. The controls that carry the weight do not depend on the container boundary:
credentials are selected per run, the grant is pinned to the script's hash, and the audit
log is gateway-side, so a stolen credential's use surfaces as writes with no matching grant.

A stolen runner token claims only that vessel's started runs, once each, and how long it
works depends on the dind mode. Under gvisor dind the agent may read the token inside its own
sandbox, but that token stops authenticating seconds after its pod is deleted or 10 minutes
after it was issued, whichever comes first, and no kubelet credential mints another. Under
privileged dind node root reads each fresh token as the kubelet writes it, and it also holds
the kubelet's own credentials, which can obtain a pod-bound runner token for any pod on that
node with a longer lifetime that the gateway does not check. There a stolen token works until
its pod is deleted, which can be hours, and losing node root does not end it sooner.

Two further limits stated plainly:

- **Hash-pinning pins the entrypoint, not the world.** An approved script that
  reads a data file from the PVC can be given different data after approval. This
  is mitigated by executing from a tmpfs copy the agent cannot write and a fixed
  PATH with no PVC directory (so a `$PATH` shim cannot replace `mongosh` between
  approval and exec), and by surfacing `source`/`.`-of-PVC-path, `curl | bash` and
  a shell `eval` (in command position — a client's `--eval` flag carrying literal
  bytes is pinned, and warning on it only trained reviewers to skip the lint) as
  reviewer-facing warnings. A data-driven script's *effect* is still not
  pinned. The reviewer is the control there.
- **Approval is only as good as the review.** A 300-line script rubber-stamped at
  02:00 is a rubber stamp. The design pushes back with hard caps (200 lines / 16
  KiB, ≤ 8 capabilities, a required blast-radius statement and dry-run) rather than
  by trusting reviewer discipline.

## Rollout

- **Phase 0 — the loop, with no power.** Shipped: propose/approve/run, the runner
  sidecar, the audit feed, the dashboard review flow, and the agent skill, with only
  `noop` grantable. Proves the UX, the hash pinning, the streaming and the review
  flow with zero new blast radius — and is the honest test of whether reviewers
  actually read the scripts.
- **Phase 1 — the write set.** One identity per datastore or deployment provider
  (secret store → ESO or existing Secrets → `modules.write-runs.credentials.capabilities`); each capability
  goes live when its Secret appears. Minted capabilities need no shared admin client:
  they mint from the run author's own run access.
- **Phase 2 — ergonomics, durability, hardening.** Shipped: standalone run pods
  (`vessel.runner.mode: pod`) and sandboxed (gVisor) dind (`vessel.dind.mode: gvisor`).
  Remaining follow-ups: grants beyond the default ceiling, parameterised runs,
  TokenRequest-minted k8s credentials, and **runbook graduation**: any
  script approved twice should become a tested CLI subcommand via a normal
  PR. The approval queue is then also a backlog of ops work that deserves to be code
  — which is the outcome we actually want.

### Success criteria

- Ops tasks that previously ended in "please run this" complete inside the session
  through the approved loop rather than manual laptop execution.
- Median approve → finished latency under a minute for short runs.
- Zero writes by any identity in this system without a matching approved grant in
  the audit log. Any such write is a Sev-1 on the mechanism itself.
- Median approved script under ~40 lines. If it climbs, the caps are wrong or
  scripts are doing work that belongs in a PR.

## Where the code lives

| Concern | Path |
|---|---|
| The `write-runs` feature module (switch: Helm `modules.write-runs.enabled`) | `gateway/modules/write-runs/`, `frontend/src/modules/write-runs/` |
| Capability registry + optional providers | `pkg/writerunsapi/`, `pkg/writerunsapi/providers/{k8s,gcs,mongo,rabbitmq}/` |
| Store (grants, budget, audit) | `gateway/modules/write-runs/runs/store.go` |
| Lifecycle authority + session notifications | `gateway/modules/write-runs/runs/decide.go` |
| Grant/stuck-run janitor (the module's `sweeper` worker) | `gateway/modules/write-runs/runs/sweeper.go` |
| Agent surface | `gateway/modules/write-runs/agent.go` |
| `write-runs.runs`, the service other modules decide through | `gateway/modules/write-runs/runs/service.go`, `pkg/writerunsapi/runs.go` |
| Credential handoff (runner surface) | `gateway/modules/write-runs/runner/` |
| Its mount: `h.Sidecar(h.Runners().Authenticate)` and nothing else | `gateway/modules/write-runs/module.go`, pinned by `runner_routes_test.go` |
| Runner-token review, dispatch queue, run heartbeat (core's `moduleapi.Runners`) | `gateway/internal/runnerapi/` |
| Dashboard surface + pending-runs overlay | `gateway/modules/write-runs/dashboard.go` |
| Shared hash / lint / wire contract | `pkg/runspec/` |
| The runner binary | `cmd/poseidon-runner/` |
| Sidecar + its projected token | `operator/internal/controller/runner_sidecar.go` |
| Dispatch drain (CR queue → nudge) | `operator/internal/controller/run_dispatch.go` |
| Schema (`write_runs`) | `gateway/modules/write-runs/migrations/` |
| Review UI | `frontend/src/modules/write-runs/RunApprovalCard.tsx`, `RunsPage.tsx` |
| Agent-facing instructions | `packs/modules/write-runs/skills/request-write-run/SKILL.md` |
