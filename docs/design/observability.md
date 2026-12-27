# Observability — logs, metrics and traces

How Poseidon's control-plane binaries (`gateway` and `operator` push logs, metrics
and traces over OTLP via `pkg/obs`; `poseidon-runner` and `poseidon-init audit-proxy`
push their logs the same way, the audit proxy its `poseidon.audit` lines with the same key contract) and its browser bundle emit telemetry, and the
invariants that keep the signals joinable. Read this before changing anything
under `pkg/obs/`, `frontend/src/telemetry/`, or the `observability.*` chart
values.

Several of the rules below are load-bearing across repos: the log pipeline
and collector routing that consume these signals (the deployment's collector and
store, e.g. ClickHouse) are configured by the deployment, and neither side fails loudly on a rename.

## Every binary logs JSON on stdout; gateway and operator also push it over OTLP

`pkg/obs.Logger(service)` is the one logger the gateway, operator and
the write-run runner install; the operator reaches it through
`logr.FromSlogHandler`, which carries controller-runtime's `WithName`/
`WithValues` into slog attributes and maps `V(1)` below info. Severity is
something the sender **states** — `severity`, `message`, `trace_id`,
`span_id`, `service` — because a collector that has to guess gets it wrong:
console-encoded text carries no level, so GKE's agent fell back to the output
stream and filed every one of the operator's DEBUG lines as an
ERROR. A pipeline reading stdout parses those exact names into `otel_logs`'
first-class columns and neither side fails loudly on a rename — the column just
goes empty. `WARNING`, not slog's `WARN`.

Once `obs.SetupLogs` runs (an OTLP endpoint and `observability.logs.enabled`),
the same `Logger` also hands every record to the OTel slog bridge, so the
gateway's and operator's logs arrive with their resource, severity and span
context already set and no collector parses them. Stdout JSON stays by default
so `kubectl logs` works and a deployment without a collector still has logs;
`observability.logs.console: false` (`POSEIDON_LOG_CONSOLE`) makes OTLP the only
sink while export is on, so a node log pipeline does not ship each line twice.
Panics and the Go runtime's own output go to stderr either way. A run pod gets
the gateway's own `OTEL_EXPORTER_OTLP_ENDPOINT`, `POSEIDON_LOGS_ENABLED` and
`POSEIDON_LOG_CONSOLE` (`podlayout.RunPodConfig.LogEnv`) and egress to the
collector. The vessel's audit proxy exports to `POSEIDON_AGENT_OTLP_ENDPOINT` as
`poseidon-vessel` with no `poseidon.harness` (so it lands in `otel_logs`, not
`agent_logs`), OTLP only, and falls back to JSON on PID 1's stdout without a
collector. Envoy's access logs go to `ingress.envoy.accessLog.otlpService` over
OTLP when it names a collector Service (on stdout too only with
`observability.logs.console`); Envoy's own logs, everything else in a vessel
(dind, the harness, hook scripts) and Postgres are left to the node's log pipeline.
Level comes from `POSEIDON_LOG_LEVEL` (chart value
`observability.logLevel`), and it defaults to **info** — the reconciler's
per-vessel chatter is debug-level and must not ship in production.
**A log line reaches its trace only if the ids are put there deliberately**,
and the two binaries need different answers. `slog.Info(...)` hands its handler
`context.Background()`, so the gateway's request-path logging uses the
`*Context` variants (`slog.InfoContext(ctx, …)`) and the handler derives the
ids; the logr API has no context parameter at all, so nothing can be derived
through the operator's bridge — `obs.ContextWithSpanLogger` stamps
`trace_id`/`span_id` onto the reconcile's logger as **values** where a span
opens, which the OTLP handler lifts back into the record's span context
(`otlpHandler`) and a stdout parser lifts into the same columns. Both failures are
silent (the column just goes empty): spans arrive by the thousand beside
zero correlated log rows.

## Metrics push over OTLP; nothing scrapes Poseidon

`pkg/obs.SetupMetrics`
gives the gateway and operator a MeterProvider that pushes OTLP/gRPC to the
deployment's OTel collector every 60s, the same path its other
services can use. The operator additionally bridges controller-runtime's
Prometheus registry through the same connection
(`contrib/bridges/prometheus`), so `controller_runtime_reconcile_*` /
`workqueue_*` arrive with zero scrape infrastructure; its `/metrics` on
`:8443` (TokenReview/SubjectAccessReview-gated) exists for local debugging
only. Two invariants are load-bearing: **meter scope names are Go module
paths** (`pkg/obs` `ScopeGateway`, `ScopeOperator`) because a collector may
silently route scopes with other prefixes to different tables
(`newMeter` refuses any scope that is not a module path), and
**metric attributes come from closed enums only** — never a vessel name,
pod name, or email; the typed helpers in `pkg/obs/instruments.go` clamp
unknown values to `other` and the unit tests assert the exact key sets.
Custom instruments cover vessel startup (`poseidon.vessel.startup.duration`,
measured CR-created→pod-Ready via a one-shot `poseidon.codes/startup`
annotation), transitions, exposure-object inventory,
retention age, prompt delivery, SSE streams, external-call
latency). An outbound call made under `obs.WithCaller` carries a `caller`
attribute on `poseidon.external.call.duration`, `http.client.request.duration`
and its span, so the shared GitHub budget is spent per feature, not per process.
A module adds its own callers, call peers and vessel/prompt sources with `obs.RegisterCallers`,
`obs.RegisterCallPeers` and `obs.RegisterSources` at startup; an unregistered value records as `other`.
Both HTTP histograms are **cumulative**: count a window as the per-series
(pod, start time) maximum, never `sum(Count)` over rows. Config: `observability.otlp.endpoint` (unset or empty = no exporter,
so a gateway run in a vessel, on a laptop or under `go test` never pushes to the
production collector; the operator also hands it to vessels for agent traces,
docs/design/agent-tracing.md), `observability.metrics.enabled`,
`observability.metrics.interval` (a duration, rendered as the milliseconds `OTEL_METRIC_EXPORT_INTERVAL` requires).

## Traces are OTLP too, and a Vessel CR carries the trace across the process boundary

`pkg/obs.SetupTraces` gives the gateway and operator a
TracerProvider pushing to the same collector, plus the W3C propagator.
The gateway wraps its mux with `otelhttp` (`obs.TracedHandler` outside every
middleware, `obs.RouteTagged` directly around the mux so `http.route` is the
~70-value mux *pattern* and not the concrete URL), wraps every outbound client
transport, and hands the pgx pool an `otelpgx` tracer — which is also where
`http.server.request.duration` and `db.client.operation.duration` come from.
The operator's model is deliberately narrow, because a session lives for hours:
**no long-lived spans** (bounded `vessel.startup` / `vessel.wake` /
`vessel.sleep` / `prompt.deliver` correlated by
`poseidon.vessel.name`, never one span per session) and **no span for a no-op
reconcile** — a pass gets a span only when it acts or errors, so a reconcile
storm shows as a `controller_runtime_reconcile_total` spike with no spans
beside it. Continuity comes from the CR: the gateway stamps the request's
traceparent as `poseidon.codes/traceparent` and the operator **links**
`vessel.startup` to it (a link, not a parent — the reconcile lands minutes
later and has to survive a restart and a leader-election handover), so one
trace runs from a Chat message to a running pod. Span attributes are an
**allow-list** (`pkg/obs/spans.go`: vessel name/kind/owner, prompt source)
asserted key-for-key by unit test; prompt bodies, transcripts
and credentials never reach a span, and `poseidon.vessel.owner` — the raw
email — is startup-spans-only and **never** a metric attribute. Config:
`observability.traces.enabled`, sharing `observability.otlp.endpoint`'s
unset-or-empty kill switch.
Volume is controlled per route, never by ratio sampling — the point of the
no-op-reconcile rule is to keep 100% of what matters. Machine polls are the
exception that needs a mechanism: `obs.SuppressPaths` marks a request so
neither its server span nor the spans *other* instrumentation starts from its
context are recorded, which is what `/auth/verify` uses (every open dashboard
tab re-checks its token every few seconds, and those checks stay in the
metrics while leaving the traces). A plain otelhttp filter is not enough for
a poll that reaches other instrumented layers — it would drop the server span
and leave a child span (e.g. the poll's Postgres query) exporting as an
orphan root. `/health` is
filtered out of both signals, and otelpgx's pool-acquire spans are off: they
were 40% of every span Poseidon emitted, and the pool's own gauges answer
"is it saturated" better than one span per query: `poseidon.db.pool.connections`
(by state), `poseidon.db.pool.max` and the per-borrow `poseidon.db.pool.acquire.duration`.
**A page-load request says where its time went.** `obs.RouteTagged` tallies every
statement and pool wait a request causes (`db.Tracer` counts them into the context's
`obs.RequestWork`), records `poseidon.http.db.calls` by route and puts
`poseidon.db.calls`/`poseidon.db.acquire.wait_ms` on the server span; a list read
(`GET /api/sessions`, the chats feed) opens a `feed.<phase>` span per phase and records
`poseidon.feed.phase.duration` {feed, phase}, both closed enums.
**A startup is a waterfall, not a bar.** `vessel.startup` alone says a boot took
93s and nothing about where the 93s went, so each phase that can dominate it —
`vessel.credentials`, `vessel.exposure.reconcile`,
`vessel.pod.create`, `vessel.wait.ready` — is a child span emitted as that phase
completes, plus any `prompt.deliver` that lands inside the window. The problem
they pose is that startup spans many reconcile passes minutes apart and the
envelope can only be emitted at the end, so its children would have nothing to
point at: the operator therefore **decides `vessel.startup`'s trace and span id
on the first acting pass and writes them to the CR**
(`poseidon.codes/startup-trace`), parents every phase to them, and emits
the envelope last with those exact ids — which needs `obs.WithForcedSpanIDs`
plus an SDK `IDGenerator` shim, the one place Poseidon overrides id generation.
Reading the identity back off the CR is also what makes it survive an operator
restart mid-startup. The same annotation is what lets an in-progress startup's
**log lines** carry `trace_id`/`span_id` from the top of a pass, before any span
in that pass exists — the one window where that is knowable, and the reason a
startup's operator narrative is joinable to its waterfall. Everything is gated
on `startingUp` (the startup annotation still `pending`), so a wake and every
steady-state pass emit no phases at all.

## The trace starts in the browser, and the dashboard's runtime config arrives with the document

`frontend/src/telemetry/` registers the OTel web SDK as
`poseidon-frontend`: document-load spans, one `route.change` span per
client-side navigation (measured to the first paint after it, pattern-reduced
to `/chat/:id` so ids stay out of the attribute, and tagged
`poseidon.route.via` = `rail` | `segment` | `menu` when a top-bar control caused
it), and fetch spans whose
traceparent extends the gateway's trace one hop left. Propagation is
**same-origin only** — the gateway serves the bundle, so the API is the same
origin and `propagateTraceHeaderCorsUrls` stays empty rather than leaking a
header to a third party. Sampling is 100%: a browser emits few spans next to the gateway, and a
sampled trace is a trace missing its left end. Two things follow from one
gateway image serving every environment: the collector endpoint **cannot** be
a Vite build-time variable, so the gateway substitutes
`__POSEIDON_RUNTIME_CONFIG__` in `index.html` (`web.RuntimeConfig`) with
`POSEIDON_BROWSER_OTLP_ENDPOINT` — the frontend collector's *public*
OTLP/HTTP route, since no browser can reach the in-cluster gRPC one — plus
`OTEL_RESOURCE_ATTRIBUTES` verbatim, so browser spans carry the same
`service.namespace`/`deployment.environment`/`service.version` as the Go
binaries'. An unsubstituted placeholder (vite dev, or a build served by
anything else) parses to no config and the SDK never registers, which is also
the empty-endpoint kill switch. Export errors go to `console.debug` through
the global error handler and nowhere else.
**Who made a span is a module's call.** Core stamps no viewer attribute: a module's
`spanAttributes(user)` names the keys its trace store reads (`telemetry/viewer.ts`), so a
deployment can match its backends' identity attributes without core choosing a key or putting an
email on every span.
**Readiness is its own span.** `route.ready` runs from navigation intent (a link click
or top-bar control; `navigationStart` on a cold open) until the page calls
`useRouteReady(route, ready)` and its content has painted — for `/chat/:id`, the
transcript committed with the composer. `poseidon.route.kind` is `cold`/`warm`,
`poseidon.route.outcome` `ready`/`denied`/`failed`, and `poseidon.route.hidden` marks a
load that spent time in a background tab, so foreground percentiles filter it out.

## Access audit: who opened which vessel, as log lines with a fixed key set

Every human entry into a vessel is a JSON log line with `logger` =
`poseidon.audit` (`pkg/accessaudit`), read by Grafana out of
`otel_logs.LogAttributes` by key — so, like the keys above, a rename silently
empties a dashboard panel. Keys: `event`
(`access.start` | `access.end`), `access_id` (UUID), `user`
(lower-cased email), `vessel`, `src_ip` (the right-most `X-Forwarded-For` hop, else the peer), `channel` (`ttyd` | `vscode`),
`duration_ms` / `bytes_in` (client→vessel) / `bytes_out` (access.end only).
There is no recording, alerting or dashboard tab; this is the whole feature.

The same logger carries each write run's lifecycle (`run.proposed` | `run.approved` | `run.rejected` |
`run.started` | `run.finished` | `run.expired` | `run.withdrawn`, keys `run_id`, `status`, `vessel`, `author`,
`approver`, `actor`, `approval_hash`, `capabilities`, `exit_code`) and every secret delivery to a vessel
(`secrets.delivered`, keys `vessel`, `owner`, `secret_names`: env names and `vcs:<host>`, never a value), and every save in Settings › Modules (`settings.changed`, keys `actor` (email), `module`, `settings`: the
changed keys, never a value), for SOC 2 evidence and SIEM export. `author`, `approver` and `owner` are `users.id`, not emails (`access.*`'s
`user` is an email); `actor` is who made the change as the run's trail records it (an email, a vessel name or
`gateway`); `secret_names` is comma-joined.

| Emitter | ServiceName | Events |
|---|---|---|
| gateway `/auth/verify` | `poseidon-gateway` | `access.start` for a ttyd `/ws` or a VS Code window's first websocket |
| vessel `poseidon-init audit-proxy` (in front of ttyd :7681 and code-server :8931) | `poseidon-vessel` | `access.end` when that websocket closes |
| gateway `write-runs` Decider (`runs/service.go`) | `poseidon-gateway` | `run.*`, once per committed transition |
| gateway `GET /agent/secrets` (`agentapi/secrets.go` `serveEnv`) | `poseidon-gateway` | `secrets.delivered`, once per delivery (every vessel boot and token refresh) |
| gateway `PUT /api/settings/modules/{id}` (`modsettings/http.go`) | `poseidon-gateway` | `settings.changed`, once per save |
| gateway `write-runs` `POST /runner/claim` (`runner/handler.go`) | `poseidon-gateway` | `secrets.delivered` with `run_id`, `owner` the run's author, once per claimed run |

The browser stream goes Envoy Gateway → pod without touching the gateway, so the
gateway puts its `access_id` in an `X-Poseidon-Access-Id` response header, Envoy
forwards it upstream (`SecurityPolicy.extAuth.http.headersToBackend`, so a client can't forge it), and
the in-pod audit proxy logs `access.end` under that id when the socket closes.
A websocket without the header (asset loads, VS Code reconnects) is proxied but
not logged, which keeps start and end paired.
