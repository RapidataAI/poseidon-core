# The OpenCode harness — design

Status: **OpenCode runs through core's harness boundary as the opt-in `openrouter` module**, on `openrouter/`
models and, where the deployment configures one, an OpenAI-compatible endpoint's. [harness-boundary](./harness-boundary.md) defines the capabilities, the delivery state machine and
the PVC receipt; [harness-contract](./harness-contract.md) the descriptor, the operator adapter and the in-pod
directory. This note holds what OpenCode adds.

| Piece | Where |
| --- | --- |
| Module (descriptor, `openrouter/` prefix, catalog `GET /api/models/openrouter`, OpenRouter key) | `gateway/modules/openrouter` |
| What another harness module running OpenRouter models shares (prefix, key, refusal) | `pkg/openrouterapi` |
| Operator adapter | `gateway/modules/openrouter/operator` (`OpenCode()`), installed by `operator/cmd` |
| In-pod directory & CLI (MIT) | `gateway/modules/openrouter/image/`, shipped in `poseidon-core-module-openrouter` (mounted at `/opt/poseidon-modules/openrouter`) |
| Picker, availability and key slot | `frontend/src/modules/openrouter` |

Switch it on with `modules.openrouter.enabled: true`; a deployment without the `claude` module also sets
`gateway.defaultHarness: opencode`. A session on an `openrouter/` model needs an OpenRouter key: a person's own
(Settings › Credentials) or the deployment's shared one an admin installs.

## A self-hosted endpoint

`modules.openrouter.providers` adds one OpenAI-compatible endpoint (vLLM, Ollama, LiteLLM), deployment-scoped
only: a URL a person could set would let them point the pod's key, or the gateway, anywhere.

- **The id is the model prefix**: `local` runs `local/<model id>`, in OpenCode only (`ExclusiveModelPrefix`).
  A prefix another module claims fails the gateway's boot by name.
- **Models are listed, never discovered**: `/v1/models` says nothing about tool calling. Each appears in the
  picker under OpenCode, served with the OpenRouter catalog (`providers`), which still answers while OpenRouter
  is unreachable. `contextLength` with `outputLength` becomes OpenCode's `limit`, which drives compaction.
- **The key, if any, comes from a Secret in `sessions.namespace`** (`apiKeySecret`), as
  `OPENCODE_PROVIDER_KEY_<ID>` on every vessel, referenced as `{env:…}` so it stays off the PVC. It is never a
  usercreds `openrouter` key, and a model on the endpoint needs no OpenRouter key.
- **In the pod** `POSEIDON_OPENCODE_PROVIDERS` becomes the `provider.<id>` block (`@ai-sdk/openai-compatible`,
  `options.baseURL`, `models`) and `<id>` joins `enabled_providers`, which stays an allowlist. A vessel with no
  model takes OpenRouter's default when it has the key, else the endpoint's first model.
- **Vessels need egress to `baseURL`**: a profiled vessel only through `sessions.profileEgress`.
- **Small local models call tools worse**: expect failed edits and loops from models that fit on one GPU.

| Capability | OpenCode |
| --- | --- |
| Readiness | base session + the serve daemon's authenticated `/api/session` |
| Deliver | `POST /api/session/<id>/prompt`, our message id, `delivery: queue` |
| Confirm | the message or its inbox entry, read back by id |
| Observe | a plugin bridges the daemon's event bus to the Claude-shaped hook scripts |
| Transcript | relay reads the turn's reply over the API |
| Resume | sessions in the daemon's on-PVC store |
| Ask | the plugin answers the blocking question form |

## The daemon executes, the pane renders

- **One `opencode serve` per pod runs every turn**; the pane is a client (`opencode --server <url> --session
  <id>`), so an admitted prompt runs with no live TUI and there is no pane-paste fallback.
- **Every route needs the daemon's password** (Basic auth, user `opencode`, from
  `/run/poseidon/opencode-password`). An unauthenticated `GET /session` answers 200 with the web app's HTML.
- **The entry id is baked into the message id** (`msg_poseidon<cleaned-id>`), with `delivery: "queue"`; the
  default `steer` would inject into the running turn. Re-posting an id adds no second turn.
- **Confirmation reads the message or the inbox**: a prompt queued behind a running turn sits in
  `GET /api/session/<id>/inbox` until it drains, so a timed-out attempt has nothing to withdraw.
- **Model and agent are session state**, switched over the API before the prompt is admitted.
- **A question is a blocking form.** The plugin hands `form.created` to `poseidon-event` as an
  `AskUserQuestion` `tool.started` and, once that refuses it, answers the form itself so the turn ends; a question the gateway did not
  record stays pending and pings the requester.
- **The plugin loads once per workdir, the event stream is server-wide**: event arms filter on their own
  directory and skip child sessions.
- **Permissions are config**: build mode writes `permission: {"*": "allow"}` into `opencode.json`, plan mode
  none.
- **OpenRouter plus the deployment's endpoint, nothing else.** An `openrouter/` session needs
  `OPENROUTER_API_KEY` (428 `needs_openrouter_key` at spawn, a failed boot as backstop), and the
  `enabled_providers` allowlist keeps env vars in the pod from activating a second billing account.
- **Gate on `/api/session`, not `/api/health`**, which answers before sessions are serviceable.
- **State is pinned to the PVC by symlinks**, never `XDG_DATA_HOME`, which also moves mise's shims.

## Pinning, MCP and tracing

- **Re-verify the delivery path above on a pin bump** (Renovate's `harness` rule): the CLI's serve API is
  not a public contract.
- **MCP**: `gateway/modules/openrouter/image/harnesses/opencode/render-mcp` writes the packs' servers into `opencode.json`'s `mcp` key with `jq`,
  a bearer `${VAR}` as OpenCode's `{env:VAR}`, so credentials stay off the PVC. `opencode serve` never
  re-reads its MCP map, so it starts in `boot post`, after `render-mcp`.
- **Tracing**: `poseidon-opencode-plugin.js` and `poseidon-opencode-turn-end.sh` emit log events through
  `poseidon-init emit-otel --service opencode`, mapping each turn end to the assistant messages not yet seen
  in `/api/session/:id/message` (watermark `$DATA_DIR/.opencode/otel-<sid>`).
