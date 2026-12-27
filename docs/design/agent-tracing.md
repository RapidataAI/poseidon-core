# Agent tracing: what the agent did, per turn, per harness

Poseidon's own telemetry (`docs/design/observability.md`) covers what the gateway
and operator did. It says nothing about what happened *inside* a vessel: what the
person asked, which tools ran and failed, which model answered, what a turn
cost. Each vessel exports its harness's turn and tool events to the deployment's
collector, which writes them to the deployment's store (ClickHouse's `otel.agent_traces`
and `otel.agent_logs`, for example). Those tables carry prompts and tool output,
so the collector scrubs secrets on the way in, with a copy of
`pkg/secretscrub`'s patterns.

This is a different stream from `pkg/obs`, not more of it. The signal is an LLM
transcript, not request latency. A harness with a native OpenTelemetry exporter
(Claude Code) configures it; one without emits canonical log events from its hooks
through `poseidon-init emit-otel`. Each out-of-tree harness module documents its own.

## The path

One example setup: an in-cluster collector at `poseidon-otel-collector.poseidon:4317` writing to
ClickHouse. Any OTLP endpoint and store work the same way.

```
operator ──stamps──▶ vessel pod env           harness / hook emitter                 OTel collector             ClickHouse
  observability.     POSEIDON_AGENT_OTLP_  ─▶ claude: settings.json env           ─▶ poseidon-otel-collector ─▶ otel.agent_traces
  otlp.endpoint      ENDPOINT, …_OTEL_        another: its own exporter, or          .poseidon:4317 (gRPC)     otel.agent_logs
                     RESOURCE_ATTRIBUTES        poseidon-init emit-otel --service <h>
```

The operator reuses the endpoint it already pushes its own telemetry to
(`observability.otlp.endpoint`, its `OTEL_EXPORTER_OTLP_ENDPOINT`). It stamps
`POSEIDON_AGENT_OTLP_ENDPOINT` and `POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES` on
every harness (`agentTelemetryEnv` in
`operator/internal/controller/vessel_pods.go`). An empty endpoint stamps
nothing, so nothing is exported. These names are Poseidon's own and no SDK reads
them.

| Harness | Configured by | `service.name` | Signals |
| --- | --- | --- | --- |
| Claude Code | `poseidon-init` writes `settings.json` `env` (`claudeOTelEnv`) | `claude-code` | traces + log events |
| a hook-emitted harness | its hook shim → `poseidon-init emit-otel --service <id>` | `<id>` | log events only |

**A hook-emitted harness** invokes `poseidon-init emit-otel --service <name>` asynchronously (detached,
5 s export timeout, no retries, always exits 0) so telemetry never sits on a turn boundary or fails a
hook. Its shim maps the CLI's own events onto the canonical schema below: the human turn → `user_prompt`,
each tool → `tool_result`, a failed turn → `error`, and at turn end each new model call it finds in the
CLI's transcript (watermarked so none repeats) → `api_request` + `assistant_response`.

The headless `claude -p` side passes (`gateway/modules/claude/image/harnesses/claude/title`,
`gateway/modules/claude/image/harnesses/claude/suggest`) read the same `settings.json`. They export under
their own `session.id`, and their cost counts toward the vessel's.

## The contract with the collector

The deployment's OTel collector routes on resource attributes.
Neither side fails loudly on a rename: rows just stop arriving.

- **Transport:** OTLP/gRPC on `:4317` only.
- **`service.name` allowlist:** the collector keeps only the service names the
  deployment's harnesses use (core's: `claude-code` and `opencode`). Telemetry that carries
  `poseidon.harness` under any other service name is dropped. A harness upgrade that renames its
  service silently stops its traces.
- **Resource attributes on every record:**
  - `poseidon.harness`: the vessel's harness id (`claude`, `opencode`, or an out-of-tree module's).
  - `poseidon.vessel`: the Vessel name.
  - `poseidon.owner`: the owner's lower-cased email.
  - `poseidon.parent`: the parent Vessel. It is present but empty for a root.

## Canonical `agent.*` log schema

Every hook-emitted harness emits the same `LogAttributes` (with `event.name`
mirrored for backwards compatibility with pre-rollout queries):

| Attribute | Events | Type / meaning |
| --- | --- | --- |
| `agent.event` (`event.name`) | all | `api_request` \| `user_prompt` \| `assistant_response` \| `tool_result` \| `error` |
| `agent.session_id` | all | Conversation / session id |
| `agent.model` | all (when known) | Model id |
| `agent.tokens.input` | `api_request` | Uncached input tokens |
| `agent.tokens.output` | `api_request` | Output tokens |
| `agent.tokens.cache_read` | `api_request` | Cache-read input tokens |
| `agent.tokens.cache_creation` | `api_request` | Cache-creation input tokens (`0` if none) |
| `agent.tokens.total` | `api_request` | `input + output + cache_read + cache_creation` |
| `agent.cost_usd` | `api_request` | Reported cost in USD (`0` when unmetered/unreported) |
| `agent.prompt` | `user_prompt` | User prompt text |
| `agent.response` | `assistant_response` | Assistant reply text |
| `agent.tool.name` | `tool_result` | Tool name |
| `agent.tool.input` | `tool_result` | Serialized tool arguments |
| `agent.tool.output` | `tool_result` | Tool output / error text |
| `agent.tool.success` | `tool_result` | Boolean success flag |
| `agent.duration_ms` | `tool_result` (when available) | Tool execution duration in milliseconds |
| `agent.error` | `error`, failed `tool_result` | Error message |

## The env-scoping invariant

`pkg/obs` exports whenever `OTEL_EXPORTER_OTLP_ENDPOINT` is set. A gateway or
operator built and run inside a vessel must never push to the production
collector, so neither that variable nor `OTEL_RESOURCE_ATTRIBUTES` may reach the
vessel's shells. The export config lives on the harness process alone:

- **Claude Code.** It applies `settings.json` `env` to itself, and most of that
  env does reach its Bash tool. Claude Code
  2.1.322 does not pass `OTEL_*` on to its tools. On top of that, the endpoint is
  set only through the signal-specific `OTEL_EXPORTER_OTLP_{TRACES,LOGS}_ENDPOINT`,
  never the generic one. A probe calling `obs.SetupTraces`, run with `go run`
  from Claude's Bash tool, reports it disabled, with no `OTEL_*` in that shell.
  Re-run that check after a Claude Code upgrade.
- **A native exporter that passes its env to tool shells** must exclude `OTEL_*` from them in its own
  config, and set the resource attributes on its pane process only.
- **A hook-emitted harness** never sets `OTEL_*` at all; `poseidon-init emit-otel` reads only
  `POSEIDON_AGENT_OTLP_ENDPOINT` and `POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES`.

The collector's drop of non-harness service names is a second guard. Nothing
should rely on it.

## Reading it

`otel.agent_traces` and `otel.agent_logs` have the same columns as
`otel_traces` and `otel_logs`. Attribute maps are `JSON`, so a dotted key is a
path: `ResourceAttributes.poseidon.vessel::String`. A missing path casts to `''`
or `0`.

Claude Code's log events have `LogAttributes.event.name` set to `user_prompt`,
`api_request` (with `cost_usd`), `tool_result` or `assistant_response`. All the
events of one turn share a `prompt.id`. The traces put one
`claude_code.interaction` root per turn, with `llm_request` and `tool` children.
Tool output is the `tool.output` span event.

**Tool-call mix across all harnesses:**

```sql
SELECT ResourceAttributes.poseidon.harness::String AS harness,
       if(LogAttributes.agent.tool.name::String != '',
          LogAttributes.agent.tool.name::String,
          LogAttributes.tool_name::String) AS tool,
       count() AS calls,
       countIf(LogAttributes.agent.tool.success::String = 'false'
               OR LogAttributes.success::String = 'false') AS failed
FROM otel.agent_logs
WHERE Timestamp > now() - INTERVAL 7 DAY
  AND (LogAttributes.agent.event::String = 'tool_result'
       OR LogAttributes.event.name::String IN ('tool_result', 'codex.tool_result'))
GROUP BY harness, tool
ORDER BY calls DESC
LIMIT 30
```

**Token usage per harness and vessel (canonical `agent.*` events):**

```sql
SELECT ResourceAttributes.poseidon.harness::String AS harness,
       ResourceAttributes.poseidon.vessel::String AS vessel,
       sum(toInt64OrZero(toString(LogAttributes.agent.tokens.input))) AS input_tokens,
       sum(toInt64OrZero(toString(LogAttributes.agent.tokens.output))) AS output_tokens,
       sum(toInt64OrZero(toString(LogAttributes.agent.tokens.cache_read))) AS cache_read_tokens,
       sum(toInt64OrZero(toString(LogAttributes.agent.tokens.total))) AS total_tokens
FROM otel.agent_logs
WHERE Timestamp > now() - INTERVAL 30 DAY
  AND LogAttributes.agent.event::String = 'api_request'
GROUP BY harness, vessel
ORDER BY total_tokens DESC
LIMIT 50
```
