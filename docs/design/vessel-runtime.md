# Vessel runtime

How a vessel pod runs, sleeps, wakes, is reached and stays alive. Read before touching `operator/internal/controller`, `vessel/` or the session ingress.

## One Vessel mode: `cli`

- **One Vessel mode: `cli`.** `cli` (tmux + the vessel's harness in the pod; people
  reach it through the dashboard's browser terminal) is the only mode the CRD
  accepts, and its default. There is no separate server process — a ttyd web
  terminal attaches the base `agent` tmux session, and the entrypoint stays PID 1. Chat acts as a launcher — the agent starts on the
  seeded prompt immediately, and follow-up turns that re-@mention the bot
  (plus posted GitHub reviews, and PR comments that @mention poseidon) are
  appended to the Vessel's delivery queue (`Status.PendingPrompts`, via
  `vessel.Router.EnqueuePrompt`) and drained into its tmux session by the
  operator, and replies land in the session, not in chat. Un-@mentioned
  room/thread chatter is ignored so a thread stays usable for normal human
  conversation; the exception is a reply on a thread the bot itself opened to
  ask a stakeholder question, which routes back without a re-mention.

## A vessel titles itself, in its own pod

- **A vessel titles itself, in its own pod.** The short label the dashboard,
  inbox and wake page all show (`Status.Summary`) comes from a small
  headless pass over the opening prompt on the harness directory's `title` (Haiku for
  Claude) — `vessel/poseidon-chat-title.sh`,
  run inside the vessel's *own* agent pod and POSTed back to
  `/agent/chat/title`, which the gateway stamps onto the CR. It runs in the agent
  pod because an opening message that is mostly a screenshot names in-pod file
  paths whose bytes live on the *agent's* filesystem; a separate pod would title
  the note about the attachment rather than the attachment. The same pass titles
  an extra chat a shared vessel hosts, keyed by its session key — one script, one endpoint,
  one pod. The operator only fires it (`kickVesselTitle` from `reconcileRunningPod`,
  `kickChatTitle` off the delivery path), always in the background, gated on an
  empty summary plus a pod-side marker, so an LLM call can never sit on the
  reconcile path or on prompt delivery. **A default session's title is also
  written onto its own chat row** (only while that row has none), because the
  sidebar renders `chat.title` and a chat's vessel is a conversation, which
  `/api/sessions` leaves off the board — so `session.summary` never reaches the
  sidebar row. **A generated label is a starting point,
  not the record.** It titles the *opening* prompt, which stops describing a
  session that has since moved on, so a human can overwrite either label — the
  dashboard's chat rename (`PATCH /api/chats/{id}`) — and the pass never clobbers it, since
  both gates are "only if there is no label yet". **The chat header's refresh button re-runs the
  pass on demand, over the conversation rather than the opening prompt.**
  `POST /api/chats/{id}/retitle` (author-only, like rename) builds a bounded,
  credential-scrubbed digest from the chat's Postgres transcript — the opening
  request plus the newest turns — and queues it on `Status.PendingRetitles`,
  stamping `LastActivityTime` to wake a slept pod. It is deliberately not an entry
  on `PendingPrompts`: an operator that predates the field drops the request,
  where it would have pasted the digest into the agent as a prompt. The operator
  drains it at-most-once (`drainRetitles`) with
  `POSEIDON_TITLE_MODE=retitle poseidon-chat-title.sh`: no once-only marker and no
  tools, because the digest is the whole input. Its POST is the only one that sets
  `replace`, which the gateway honours only for the calling pod's own dashboard
  chats; for a default session it rewrites `status.summary` and the chat row
  together, so the chat list and the vessel list, which render different
  fields, keep agreeing. The header reads the
  sidebar's precedence — `chat.title`, then a dedicated chat's `session.summary` —
  so an extra chat on a shared vessel shows its own title, not its host vessel's.

## Browser terminal for cli mode (ttyd)

- **Browser terminal for cli mode (ttyd).** Every cli-mode pod runs
  [`ttyd`](https://github.com/tsl0922/ttyd) on `:7681` (behind the audit proxy,
  and the pod's readiness gate) attached to the base `agent` tmux session, so a vessel
  is reachable from a laptop or phone with nothing installed. The operator routes
  `https://<vessel>.<baseDomain>/` to it through the main session ingress
  (Service maps pod port `3000 → 7681`), so the
  browser path inherits gateway OIDC auth, the wake-on-503 fallback, and the
  clean `status.url` surfaced in the dashboard. `--writable` lets the browser
  drive the agent. Launched from
  `vessel/entrypoint.sh`; wired up in
  `operator/internal/controller/vessel_controller.go` (`ensureCliService`,
  `reconcileCli`).
- **The pod checks the gateway's admission itself.** ttyd and code-server listen on
  loopback only (`17681`, `18931`); `poseidon-init audit-proxy` on `:7681` / `:8931`
  refuses every request, page or websocket, without a fresh `X-Poseidon-Pod-Auth`: an
  HMAC over the site (`<vessel>` or `code.<vessel>`), access id and expiry that
  `/auth/verify` signs with the vessel's agent token (`internal/podauth`, `agentapi.PodKeys`)
  and Envoy Gateway's `SecurityPolicy` forwards (`headersToBackend`). So another pod cannot open the terminal
  by pod IP, even where NetworkPolicy is not enforced, and a value sent to some other
  exposure admits nothing here. Unsigned, only `/healthz` answers (whether the upstream
  listens, proxying nothing) for the gateway's editor probe; the readiness probe is TCP.
  A pod without `POSEIDON_AUTH_TOKEN` refuses everything; local compose (or dev subdomain
  installs with OIDC disabled) opts out with `POSEIDON_POD_AUTH=off`. `kubectl port-forward` to the loopback port still works.
- **A laptop install serves session hosts over plain HTTP, and only under `localhost`.** An
  `http://` `gateway.publicURL` with ingress on sets `SESSION_SCHEME=http` (`hostutil.SessionScheme`):
  the operator writes HTTP:80 listeners, `http://` URLs and no Certificate, and the gateway's handoff
  speaks http. Browsers resolve every `*.localhost` to loopback, so nothing is reachable off the
  machine; the chart, gateway and operator all refuse http for any other base. Local auth gates
  these hosts through the same `/auth/verify` extAuth as OIDC (`values-quickstart-exposures.yaml`).
- **The dashboard restyles it without a new image.** ttyd reads xterm client
  options from the page's query string over its own `-t` flags, so a Terminal
  scene picked in Settings › Look (`frontend/src/components/chat/terminalScenes.ts`)
  rides in the iframe URL as a see-through theme; a visit in a new tab stays plain.
  Without a scene the URL carries the dashboard theme's own colours
  (`terminalBridge.ts`, from the `--surface-app`/`--text-*`/`--status-*` tokens).
- **The dashboard talks to the framed terminal over `postMessage`.**
  `vessel/poseidon-ttyd-bridge.js`, injected next to the clipboard script, hears only
  a parent on `<baseDomain>` (the vessel's host minus its first label) or the
  vessel's own origin: it restyles the terminal on a theme change without a reload,
  focuses it, reports whether it holds the keyboard, and hands ⌘ chords up so the
  dashboard's shortcuts still work from inside it. It never types into the terminal —
  a page on another vessel's subdomain must not be able to drive this one. Showing the
  Terminal tab gives it the keyboard; a vessel on an older platform never answers and
  stays a plain, click-to-type frame. The page also inlines the dashboard's default
  mono face (JetBrains Mono), which the vessel's origin cannot load from the dashboard.
- **A dropped terminal socket redials without losing what's typed.** ttyd 1.7.7 drops
  keystrokes once its socket closes and, after a socket error, waits for ⏎ to reconnect.
  `vessel/poseidon-ttyd-reconnect.js` wraps ttyd's WebSocket: it redials with backoff,
  holds typed input (not resizes or flow control) and sends it after the new handshake,
  with a corner badge meanwhile. After two minutes it hands the close to ttyd, so a
  sleeping vessel isn't woken by a forgotten tab; input held so far goes out after ⏎.
  Something on the path between the browser and the ingress cuts a connection after about
  30s of silence, so ttyd pings every 10s (`--ping-interval`); at 30s a quiet terminal
  dropped every 30–130s.
- **Copying reaches the laptop's clipboard over OSC 52.** tmux's mouse mode owns
  selection, and ttyd 1.7.7's xterm.js drops OSC 52, so tmux and Claude Code copies
  never left the pod. The image serves ttyd's own page with
  `vessel/poseidon-ttyd-clipboard.js` added (`--index`): write-only, a clipboard
  read is never answered; where the browser refuses a write no gesture led to
  (Safari, Firefox), the next ⌘C with nothing selected delivers it. Option-drag
  (`macOptionClickForcesSelection`) selects natively past tmux. Drop the script once
  a ttyd release ships `@xterm/addon-clipboard`.
- **A pasted image reaches the agent as a file path.** xterm.js pastes text only, and
  Claude Code's own image paste reads the pod's clipboard, which is empty. The same
  script takes an image-only paste, POSTs it to the audit proxy's `/__poseidon/paste`
  (ttyd channel only; `cmd/poseidon-init/paste.go` writes it under
  `$TMPDIR/poseidon-paste/`) and pastes the returned path, which Claude Code attaches
  as `[Image #N]`. The `X-Poseidon-Paste` header forces a CORS preflight nothing
  answers, so another site can't post into the pod.

## Sleep + wake, not pause/resume

- **Sleep + wake, not pause/resume.** Idle cli pods are
  deleted; the PVC and Service stick around for the retention window
  (`vessel.retentionDays` → `POSEIDON_RETENTION_DAYS`). A vessel with an open PR is kept at
  least the 14-day default whatever the window, so a late review still wakes it: the gateway
  keeps the `poseidon.codes/open-pr` label level with its `prs` rows
  (`vesselbridge.OpenPRLabeler`) and `retentionFor` reads it. A new message or
  opening the terminal recreates the pod against the same volume, so the session
  resumes with all context intact. Retention is not just a storage bill: a
  retained vessel holds a session Ingress for its whole window, so this number
  times the daily session rate IS the ingress controller's idle
  baseline, which is why values.yaml names it as the lever to reach for before
  more memory.

## A chat's conversation outlives its PVC

- **Every turn end archives the vessel's transcripts** (the `transcripts` module,
  `gateway/modules/transcripts`): `vessel/poseidon-transcripts.sh snapshot`, run from each
  harness's turn-end hook (Claude's Stop and StopFailure hooks; another harness's shim at its turn end),
  detaches, skips an unchanged tree, and `PUT /agent/transcripts` a
  tar.gz of the transcript stores plus the pane registry. The gateway overwrites
  `vessels/<vessel>.tar.gz`, and beside it `agents/<vessel>.json`, the harness, provider, model and
  effort (per chat too) its Vessel CR ran; only its KSA reaches the bucket, because tool output in a transcript
  carries secrets. Poseidon never deletes a snapshot; how long one is kept, and in which storage
  class, is the bucket's own lifecycle, which the operator configures.
- **Restore on the owner's own expired vessel resumes it under its own name.** The transcripts module
  asks core for `SpawnRequest.Resume`; core re-queues the vessel's spawn with no prompt, the recorded agent
  (else the one its last `spawn_spec` named, else the snapshot's harness on its defaults) and each keyed chat's
  `chat-session-<key>` annotation, and its first boot takes the path below, whose download also writes each chat's
  recorded model and effort switch back onto the new CR's status. Nothing is renamed, so the
  split tree, `/agent/message`, PR wake-ups, module records and the chat's id and URL still line up. Core
  refuses (`not_resumable`) a vessel someone else owns, one whose CR still exists, and one hosting a
  chat channel's thread, which may belong to a newer vessel; those fall back to the fork below. The chat on screen
  is the restored one, so nothing would show that it worked: the dashboard remembers the request
  (`lib/revivals.ts`), polls the vessel's 404 away and shows it starting, and the restore download posts "This
  chat is back" into every open chat of the vessel. `GET /api/sessions/{id}` names a spawn that never applied.
- **Restore chat** (a deleted or expired chat's card, or any chat a reader may only view) spawns a
  new vessel whose chat opens on the old one's messages and tool calls, then a note linking back
  (`SpawnChat.History`), and writes `restores/<new vessel>.json`. On its first boot `poseidon-transcripts.sh
  restore` downloads the old snapshot (`GET /agent/transcripts/restore`), picks the chat's own
  transcript from the pane registry and marks it as the base session's fork source, so
  `poseidon-cli-claude.sh` resumes it with `--fork-session`. Only the conversation comes back,
  never the workspace. The new vessel runs the chat's recorded agent. Another harness keeps conversations
  in stores no filter cuts by chat (sqlite, per-workdir thread files), so it forks only a vessel's single
  base chat, whose whole snapshot then unpacks in place as below; such a chat falls back to its messages. A deleted
  chat that shared its vessel restores at once: the vessel stays up for the others, so nothing waits for it to go.
- **A chat no snapshot restores comes back from its recorded messages.** No snapshot (a vessel from before the
  archive, or one that never finished a turn), a harness that cannot fork the chat out of a shared vessel, a
  resume core refuses, a source snapshot gone by download time, or a fork the vessel cannot unpack
  (`?from=messages`): the gateway then serves `restore` as `X-Poseidon-Restore-Scope: messages`, a text prompt of the
  chat's first message and as many of the latest as fit 96 KiB (a harness takes it as one argv string), which
  `poseidon-transcripts.sh` stages as `.poseidon-initial-prompt`. The chat stream drops its echo (the
  `transcripts.salvage` relay); the note under the copied history says the agent has the messages, not the tool calls.
  A vessel that cannot unpack its own snapshot asks the same way: its own chat gets its messages as that prompt, and
  each other open chat gets them queued into its session. The gateway reads the snapshot through while it streams it,
  so a broken one is never announced as restored.
- **A vessel that lost its disk gets every chat back, in place.** Only the same vessel comes back under its name, so a
  first boot that finds the vessel's own snapshot means it was resumed or its CR outlived its PVC (a move between
  clusters, a lost disk). The gateway then streams that snapshot whole, ahead of any restore mark,
  and `poseidon-transcripts.sh restore` unpacks it where it was, without the pane registry (the chat
  stream would relay old turns again) and without overwriting a file. The disk counts as booted, so
  every harness resumes its workdir's own conversation and the opening prompt is not run again. The
  entrypoint restores before any harness daemon starts, so a daemon never indexes an empty store. A chat's
  fork annotation outlives the disk too: the operator stages a fork only for a session holding no
  conversation, so a restored fork is never cut back to its fork point, and the snapshot carries
  each session's `.poseidon-rewind-done` so a rewind is not taken twice.
- **A forked transcript is relayed only from where it forks.** `--fork-session` writes the source's
  records into the new transcript on its first prompt, so `poseidon-cli-claude.sh` lists their
  uuids in `.poseidon-chat-stream.d/inherited` before a fork or rewind, and the chat stream skips
  them; it also drops the `<synthetic>` "No response requested." Claude adds on such a resume.

## Sessions live outside the control plane's namespace

- **Sessions live outside the control plane's namespace.** Every retained
  session keeps a ClusterIP Service, and kubelet injects service-link env for
  each of its ports into every pod in the namespace — at ~1000 sessions any pod
  that cannot opt out (an ingress controller, a Postgres replica, OTel
  collectors) died on `argument list too long` before main. So
  `sessions.namespace` puts Vessels, module workloads, their pods, Services,
  Ingresses and PVCs apart from the gateway, operator and
  Postgres. Secrets only the gateway reads (MCP grants) stay in the gateway's
  namespace. A namespace move strands the sessions retained in the old one.
- **The operator holds a full Role only in the session namespace** and its cache watches only `VESSEL_NAMESPACE`;
  in a separate release namespace it may touch only its leader Lease and events, never the gateway's Secrets. Its ClusterRole keeps
  just the metrics endpoint's TokenReview and SubjectAccessReview. A Vessel in any other namespace is never reconciled.
- **One session cannot reach another, nor the control plane.** Session pods admit connections only from
  the gateway and the Envoy pods in `ingress.envoy.proxyNamespace` (plus `sessions.networkPolicy.ingressFrom`),
  whatever `ingress.enabled` says. Every session pod `poseidon-profile-egress` leaves out gets
  `poseidon-session-egress`: in the release and session namespaces only the gateway's port
  and the trace collector, everything else open — internet, kube API, other namespaces — except the
  metadata server (`sessions.networkPolicy.blockMetadataServer: false` reopens it for Workload Identity). An
  `ipBlock` is meant for cluster-external IPs: Cilium (GKE Dataplane V2) never matches a pod with one, Calico
  does, so there list the pod CIDR in `sessions.networkPolicy.egressExceptCIDRs`. `extraEgress` admits a
  release-namespace service a deployment's vessels call. Enabled modules can append
  `modules.<id>.sessionExtraEgress` rules with explicit destinations. Both lists apply
  only to unprofiled and web-enabled sessions. Restricted profiles retain their own policy.

## Liveness is the work in flight, not the parent's turn

- **Liveness is the work in flight, not the parent's turn.** A vessel that
  delegates heavily ends its own turn while its Task subagents keep working, and
  the Stop hook alone would report that as idle — which flips
  `safe-to-evict` to true and starts the idle timer against live work. One
  session lost three implementation subagents that way when the autoscaler
  drained its node ten minutes after the parent stopped. So `SubagentStart`
  and `SubagentStop` maintain each chat's `status.chats[id].subagents` (not `PreToolUse(Task)`:
  a Workflow's agents never pass through the Agent tool), and every
  whole-vessel read (`AnyBusy`, `LastBusyHeartbeat`) counts it alongside the turn
  state. A turn that ends by handing off to *background* work — a Workflow run, a
  background shell — is the same failure with no Task call to count, so the Stop
  hook also forwards the length of Claude Code's `background_tasks` list and the
  gateway records it as the chat's `backgroundTasks`, set outright on every Stop.
  While anything is in flight, every tool frame — the Workflow's agents' too, and
  from any chat origin, not only the dashboard — refreshes the chat's heartbeat;
  without that the sweep below cleared a running Workflow after 15 minutes.
  The count is a best-effort counter over a lossy hook, so it is clamped
  at zero and swept by `SweepStaleBusy`, which sweeps every chat: a turn state
  was once left to self-heal when its pod slept, but a pod
  whose idle timer keeps being refreshed — a keepalive, a surviving sidecar of an
  OOMKilled agent container — never reaches that sleep, and the chat pulsed
  "working" for as long as the pod lived.

## A pod lost mid-turn comes back and is told to carry on

- **A pod lost mid-turn comes back and is told to carry on.** A pod the operator did not
  delete — gone (`pod_vanished`), terminated with every container exiting 0 (`pod_succeeded`,
  what a node drain looks like), or taken down by its node (`node_lost`: kubelet's graceful
  shutdown reasons, or an agent container lost to a reboot) — is resumed from its PVC when it cut work off: a turn in flight
  in any chat, or an opening prompt no turn has finished yet (`Vessel.SeedTurnPending`, i.e.
  `spec.prompt` set and the own chat's `lastTurnEndedAt` empty). `sleepLostPod` queues one
  `resume` prompt per such chat's pane and sleeps the vessel, so `pendingDeliveryWake` brings it back:
  `--continue` alone reopens the conversation at an idle prompt, and the cut turn never resumes.
  The budget is `maxEvictResumes` per hour; past it the vessel just sleeps. Its echo turns into a
  system note (`chatsession.ResumePromptOpening`). Without it a spawned child evicted early in its first turn
  sleeps with its brief unworked until a human notices. A pod whose opening
  prompt has not finished a turn is also kept off scale-down (`safeToEvictFor`): its busy report
  may not have landed yet. A pod lost to memory mid-turn (the agent container `OOMKilled`, or the node
  evicting the pod for memory) spends the same budget on `ResumePromptMemory`, which tells the agent not to
  repeat the work unchanged; past the budget, or with nothing cut off, it goes `Failed`. Any other failed pod goes `Failed` with `status.failureReason`, which
  the dashboard shows.

## A live status line needs a terminal event the pod cannot be trusted to send

- **A live status line needs a terminal event the pod cannot be trusted to
  send.** The chat's "Thinking…" / "Running a tool…" line rides an in-process
  sticky in `chathub` whose only clear was the pod's own `idle` frame — one
  fire-and-forget POST from a `Stop` hook that never runs on a user interrupt and
  dies with an OOMKilled container. A lost one pinned the line forever, replayed
  to every later viewer, while the terminal showed the agent back at the prompt.
  So the Vessel, not the hook, is the authority: the chat SSE stream reconciles
  the sticky against `Status.TurnInFlight` on subscribe and on every heartbeat,
  and publishes the idle frame the pod never sent. `TurnInFlight` counts a queued
  prompt as live work, which is what keeps the cold-start "Starting your
  session…" from being swept while the pod is still waking. The browser holds
  a copy the server cannot reach: an idle frame published while its
  EventSource is reconnecting never arrives, and the server, its sticky already
  clear, replays nothing. So the dashboard drops its line on every (re)open and
  keeps only what the replay restores.

## Vessels run on their own node pool, and the session disk decides whether a pod may go there

- **Vessels run on their own node pool, and the session disk decides whether a
  pod may go there.** The chart's `vessel.nodeSelector`/`vessel.tolerations`
  pin every agent-shaped pod (vessels, podkit-built module workloads,
  balloons) to a tainted vessel node pool (provisioned outside this repo). When that
  pool attaches only some disk types, `vessel.storage.storageClass` names a
  class it can attach for session PVCs, and `pinsToPool` pins a vessel only
  when its PVC is on that class. A PVC on any other class (a PVC's class is
  immutable) is not pinned, so it schedules elsewhere rather than hang on
  `FailedAttachVolume`.

## Machine profiles are opt-in pools, and only same-disk profiles switch

- **Machine profiles are opt-in pools, and only same-disk profiles switch.**
  `spec.machine` names a profile from the chart's `vessel.machineProfiles`
  (`POSEIDON_VESSEL_MACHINE_PROFILES`, shared by operator and gateway, parsed by
  `pkg/machineprofile`). `standard` is built in and is exactly the reconciler's
  own resources, selector and session class, so its pod never changes; a
  profile the chart stops enabling falls back to it. Each profile brings its own
  resources, selector, tolerations and optional disk class, and `pinsToPool`
  gates on that class: a profile whose nodes attach a different disk type (a GPU
  pool, say) cannot switch with the others, and the
  gateway's `POST /api/sessions/{id}/machine` allows only switchable↔switchable.
  A change applies on the next pod create; balloons and module workloads stay
  on standard. The OOM banner reads the agent container's `OOMKilled` status:
  kubelet sets cgroup v2 `memory.oom.group`, so an OOM kills the whole container,
  never just a child, and the operator stamps `status.lastOOMKillTime`.

## Reaching a session must never gate running one

- **A raw TCP exposure has no proxy in front of it.** TCP names no host, so a shared address could tell vessels apart only by
  port. Each vessel's pod already has an address of its own: a headless Service gives it a DNS name (external-dns) and a
  NetworkPolicy opens the exposed ports to `vessel.tcp.from`, usually the VPN's router (`operator/internal/controller/exposure_tcp.go`).
  The name sits outside `vessel.baseDomain`, whose hosts sign people in: browsers send a host's cookies to every port.
- **Reaching a session must never gate running one.** Everything the exposure
  step builds — the browser terminal's host, the `spec.exposedPorts`
  subdomains, their wildcard cert — is a way to *reach* a pod; the way to *run*
  one is the PVC, the Service and the pod itself. So `reconcileCli` logs an exposure failure and continues
  to the pod rather than returning: returning would make an ingress
  admission webhook (`failurePolicy: Fail`) a hard dependency of every
  session start in the cluster, so a crash-looping controller would stop every pod.
  Two second-order rules keep the controller out of that state, and both are
  about the *retained* fleet rather than the live one: exposure Ingresses are
  pruned the moment a vessel loses its pod (`pruneExposureIngresses`, on the
  sleep edge *and* as a level check), and `maxIdleRequeue` caps how long a
  sleeping vessel may go without reconciling — without the cap the level check
  runs once per retention window, so a fleet that fell asleep before the prune
  existed would hold its dead hosts until then.

## A chat platform's attachment is a file, delivered by reference

- **A chat platform's attachment is a file, delivered by reference.** The channel module
  downloads a posted file with its own platform credentials and hands the bytes to
  `h.Inbound().StoreFile`; from there they take the *existing* prompt-file pipeline (`promptimg`)
  the dashboard uses: bytes to Postgres, `promptimg.Delivery` rewrites the prompt to name
  each file's in-pod path, and the refs travel `Spec.PromptImages` (new vessel,
  fetched at boot) or the queued prompt (follow-up). Bytes never ride the prompt
  queue or etcd. The bind in `inbound.Seam.Record` is load-bearing, not
  bookkeeping: `GET /agent/image/{id}` gates on the attachment's bound vessel, so
  an unbound file 404s and the agent finds the path its own prompt names missing.
  A file the module cannot fetch or bind should answer with a line in the thread rather than
  silently drop: an agent that reasons around a screenshot it never received
  is the failure mode worth spending copy on.

## Docker-in-Docker per Vessel

- **Docker-in-Docker per Vessel.** Each pod gets a dind sidecar with `DOCKER_HOST`
  (`tcp://127.0.0.1:2375`) wired up. Agents can `docker compose up` against
  a repository's compose files for integration tests. Every vessel gets it except a
  profiled one (`spec.profile`); a module workload built with `operator/podkit` can add one
  too. The org pack carries the recipe for its own stacks.

## Docker isolation

- **One deployment-wide switch picks the runtime, never the pool.** `vessel.dind.mode`
  (`POSEIDON_DIND_MODE`, `Dind` in `operator/internal/controller/dind_sidecar.go`) applies
  to every vessel (profiled ones without dind too), podkit-built module workload, sleeping vessel's run pod and
  balloon alike; there is no per-vessel or per-profile override. Both modes run `docker:29.9.3-dind`, pinned by digest there.
  - `privileged`: root, `privileged: true`. Root in that container is root on
    the node: the residual risk in `docs/design/write-access.md`. Only for a cluster with no
    `gvisor` RuntimeClass; a pod there is otherwise refused and the vessel goes `Failed` (`pod_invalid`).
  - `gvisor` (the default): every pod runs under gVisor (`runsc`; `runtimeClassName: gvisor`, GKE Sandbox on GKE), so dockerd is root
    of the sandbox's own kernel, not the node's. The sidecar is not privileged; it adds
    `NET_ADMIN`, `NET_RAW`, `SYS_ADMIN`, `SYS_PTRACE` and `SYS_RESOURCE`. GKE Sandbox does not
    support privileged mode, seccomp, AppArmor, SELinux, No New Privileges, procMount,
    bidirectional mount propagation, sysctls or hostPath. `podlayout.StripSandboxIncompatibleSecurityContext` clears the
    securityContext ones on the pod and every container (`allowPrivilegeEscalation: false`
    included); the operator never sets the other three, and the test asserts they stay out. dockerd runs with
    `--iptables=false` and an inner bridge MTU of 65000;
    `poseidon-dind-gvisor.sh`, from the platform tree the sidecar mounts, works around what GKE's
    gVisor lacks: a SNAT rule per protocol for forwarded container traffic (a bare SNAT and
    MASQUERADE are rejected, so a container's ICMP is not rewritten); `poseidon-dind-net`, to
    which container TCP and DNS are redirected so they leave from the pod's own stack (forwarded
    TCP stalls seconds per new connection, forwarded DNS loses replies); and `runc` wrapped with
    `--no-new-keyring`, because a session keyring is never freed and container starts fail for
    good after about 200. Containers resolve through the pod's own resolver. The relay accepts
    before it dials, so a connect-only probe (`nc -z`) of an address outside docker's networks
    succeeds even when nothing listens there; the connection is then reset.
    dockerd's data root is the emptyDir at `/d` on the classic `overlay2` driver: gVisor refuses
    the relative lower paths docker switches to once an overlay's options near one page, so a
    short root decides how deep an image may be (about 90 layers; 36 on the default root and
    the containerd snapshotter).
  - Scheduling: each shape has exactly one pool, whatever the mode. A standard vessel, module
    workload, balloon and sleeping vessel's run pod take `vessel.nodeSelector`/`tolerations`; a machine profile
    takes its own `vessel.machineProfiles.<name>.nodeSelector`/`tolerations` (`Dind.sandbox` adds only the
    runtime class). Under `gvisor` every one of those pools must run gVisor (a GKE Sandbox pool); GKE adds
    the sandbox node affinity and toleration from the RuntimeClass.
  - The entrypoint ships in the platform, so the operator refuses a gvisor dind vessel whose
    `spec.platformImage` is not its own (pin-platform, another org's image, repin off): the
    vessel goes `Failed` (`pod_invalid`) instead of starting a dind that never comes up. A
    wake repins first, and so does a new vessel's first pod, which a gateway on the other side
    of a deploy may have stamped.
- **What gvisor loses.** Per-container `--memory` is not enforced; the dind container's own
  Kubernetes limit still caps everything under it. kind and other nested privileged runtimes
  do not start. The agent container runs in the sandbox too, at gVisor's syscall cost.
- **Residual.** An escape to the node takes a gVisor bug. The write-run sidecar still shares
  the vessel's sandbox with dind, so its token is within reach of the agent until approved
  runs leave the vessel pod.

## A vessel is an org image plus a mounted platform

- **The platform's boot runs only what the deployment configured.** An org's toolchain config
  (package-registry credentials, say) is a file in its org image; cloud logins such as extra kubectl
  contexts are an org boot step below.

- **An org's boot steps are its image's `/opt/org/init.d/*.sh`.** The entrypoint runs each executable one in
  lexical order, after the CA bundle and before the agent starts (`vessel/poseidon-org-init.sh`); a failure
  only warns. A script exports to the session by appending `export`/`unset` lines to `$POSEIDON_ORG_ENV`.
  An org's token refreshers and database connectors belong there.

- **No public image carries Claude Code.** The org image installs `claude` on `PATH`
  (`examples/org/image` is the smallest one), and CI fails a platform image that contains it. `images/which.golden` is what poseidon-os and the platform put on
  `PATH`; each org image lists its own additions beside its Dockerfile.

- **A vessel is an org image plus a mounted platform.** The gateway stamps `spec.platformImage` next
  to `spec.image` (an org image `FROM poseidon-os`), and the operator mounts it read-only at
  `/opt/poseidon` (`withPlatform`: image volume, or an init-container copy). Both stay put while a pod
  runs; a wake moves them together to the operator's current ones (`repinOnWake`; `/data` and the pinned
  packs stay), and the gateway posts "This chat moved to platform …" into its chat. A vessel stays where it
  is with annotation `poseidon.codes/pin-platform: "true"`, on another repository's image, or with
  `vessel.repinPlatformOnWake: false`. A vessel that pins no platform runs the operator's current `VESSEL_IMAGE` and
  `POSEIDON_PLATFORM_IMAGE`. Scripts resolve through `${POSEIDON_BIN:-/opt/poseidon/bin}`, and
  `poseidon-init doctor` blocks boot on an image that misses the contract. Locally, docker-compose runs
  the same layout (a composite bake target; `docker-compose.yml` names which).

- **A module's vessel side is its own image, mounted only where it is on.** A module with `Manifest.Vessel`
  ships an image (Helm `images.modules.repository`, `{id}` for its id, always on the platform's tag). Module
  images are part of the platform pin: the gateway stamps the running ones into `spec.moduleImages` beside
  `spec.platformImage`, and wherever the operator stamps the platform (a vessel pinning none, `repinOnWake`) it
  stamps its own current set too, with each module's exposures added or taken away (`POSEIDON_VESSEL_MODULES`:
  the modules whose chart sets `modules.<id>.vesselImage` and `vesselExposures`, pinned to `Manifest.Vessel` by
  the chart test; for a deployment's own modules `poseidon-build` generates both from the manifests), so platform and modules never disagree and a module switched on or off lands at a vessel's
  next repin. Each is mounted read-only at
  `/opt/poseidon-modules/<id>`, beside the platform rather than in it: a runtime cannot make a mount point inside
  a read-only volume (`podlayout.WithModules`: an image volume each, or one init container per module copying it
  with the platform's `poseidon-init copy-platform` into one emptyDir). `POSEIDON_MODULES` names them; `poseidon-init` reads nothing else there.
  Each image's `module.json` (apiVersion 1–2: `id`, `path`, `env`, `mcp`, `hooks`, `packs`, `harnesses`; `${MODULE}` is its
  root) is checked by `poseidon-init doctor`, which refuses an apiVersion outside that range or an unknown field, a path out of the
  module, a reserved variable (`PATH`, `LD_*`, `POSEIDON_*`, …) and any bin, variable, MCP id or harness id
  two modules (or a module and the platform's `bin` or harnesses) claim, then writes `/run/poseidon/modules.env`. Boot
  wires the modules' MCP servers beside the packs' (a pack's server of the same id wins) and folds their `packs/`
  into the platform pack; their hooks run from `poseidon-event`, keyed by canonical event, for every harness
  (docs/design/harness-contract.md#module-hooks).
  A profiled vessel runs only the module MCP servers its profile names, and no module hooks.
- **Claude's harness is a module image too** (`gateway/modules/claude/image`), so a Claude vessel boots only while the claude
  module is on. Its commands live in the module's `libexec/`, off `PATH`, because a module's `PATH` may not hold a name the
  platform's `bin` has: the platform keeps each old name (`poseidon-cli-claude.sh`, `poseidon-claude`, the hooks) as a wrapper
  that runs the module's copy (`gateway/modules/claude/platform/command.sh`). The operator starts the pane and `settings.json` runs
  its hooks at those old paths, which every platform has, so operator and vessel may be of different releases in either direction.
- **Environment layers, later wins:** the container's `ENV`, `share/platform.env`, `modules.env` (`PATH` is
  the platform's `bin`, each module's `path` in id order, then the inherited `PATH`), then the org image's
  optional `/etc/poseidon/org.env`, which may override any of them. The entrypoint and `poseidon-env.sh`
  (`BASH_ENV`, and login shells through `/etc/profile.d/poseidon-path.sh`) load them once per process
  tree (`POSEIDON_ENV_LAYERS`), so a caller's own `PATH=… cmd` still wins in the shells below it.
