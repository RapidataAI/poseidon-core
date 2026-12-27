# Poseidon

**The open-source Kubernetes control plane for team coding agents.**

[![Docs](https://img.shields.io/badge/docs-poseidon.codes-0f6b66)](https://poseidon.codes)
[![Quickstart](https://img.shields.io/badge/quickstart-5--min%20local%20eval-3cc6bd)](https://poseidon.codes/start/quickstart/)
[![Starter Repo](https://img.shields.io/badge/template-poseidon--starter-1c1915)](https://github.com/RapidataAI/poseidon-starter)
[![License: MIT](https://img.shields.io/badge/license-MIT-4cb782)](./LICENSE)

Run coding agent CLIs inside isolated Kubernetes pods in your own VPC—each with a persistent PVC, Docker-in-Docker sidecar, versioned org packs, live browser terminal, and approval-gated production write runs. Idle pods sleep at **0 CPU** and wake automatically on new messages or CI signals.

**Bring your own subscriptions · Zero token resale · No vendor cloud · MIT-licensed.** Every engineer connects their own provider credential, and every pull request is attributed to the person who asked.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./website/public/images/dashboard-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="./website/public/images/dashboard-light.png" />
  <img alt="Poseidon dashboard showing a chat split across four repos, the chat list and the vessel's details" src="./website/public/images/dashboard-dark.png" />
</picture>

## What you get

- **One isolated pod per task (`Vessel` CRD):** Dedicated PVC + Docker-in-Docker sidecar + browser terminal (`ttyd`). No branch collisions, no laptop-sleeping interruptions.
- **Scale to zero between turns:** Idle pods scale to `0 CPU` while keeping `/data/workspace` warm on disk; the next message or CI check wakes the pod automatically.
- **Versioned org packs:** Share team rules, skills, and MCP servers from the gateway pack store (`Settings › What sessions get`)—pinned per session, never stale dotfiles.
- **Approval-gated write runs:** Vessel pods hold read-only production access. Mutations are proposed as one-shot scripts and run in isolated, short-lived runner pods only after human sign-off.
- **Multi-repo fleets & pluggable modules:** Split cross-repo features into flagship + child vessels, and extend Poseidon with out-of-tree Go/React modules (`pkg/moduleapi`, `@poseidon/dashboard`) without forking core: a deployment adds one from any git repository with a line in `poseidon.yaml`, and `poseidon-build` generates its gateway, operator, dashboard and images.
- **Your choice of agent:** Core runs Claude Code from your org image, and OpenCode with no image build on OpenRouter or a self-hosted OpenAI-compatible endpoint. Other agent CLIs plug in as [harness modules](https://poseidon.codes/concepts/harnesses-and-modules/#supported-today).

## Who it's for

- **Teams that already run Kubernetes** and want agents next to their private services, not in a vendor's cloud.
- **Engineers who run several agent sessions at once** and want them to keep going when the laptop sleeps, from any browser, phone included.
- **Platform and security teams** who want one versioned set of rules, skills and MCP servers, read-only credentials by default, and a human sign-off on every production write.
- **One person with a homelab** can run it too: see [Solo and homelab](https://poseidon.codes/self-host/solo-homelab/).

If you just want one agent on your own laptop, run Claude Code, Codex or OpenCode directly. [Why Poseidon](https://poseidon.codes/start/why-poseidon/) compares the options.

## Get started

- **[Try it locally](https://poseidon.codes/start/quickstart/)** — about 5 minutes on `kind`, `minikube`, or Docker Desktop, with bundled PostgreSQL and a local admin login. For evaluating, not for a team.
- **[Deploy for your team](https://poseidon.codes/self-host/kubernetes-helm/)** — a private deployment repo from the **[poseidon-starter](https://github.com/RapidataAI/poseidon-starter)** template, a CI-built org image, OIDC, and a Helm or Argo CD install on your cluster. Start with the [pre-flight checklist](https://poseidon.codes/self-host/kubernetes-helm/#pre-flight-what-to-ask-your-platform-team) you can forward to your platform team.
- **[Run it for yourself](https://poseidon.codes/self-host/solo-homelab/)** — one person on a homelab or a spare k3s box: local login, bundled Postgres, OpenCode with no image build, reachable from your phone over a private network.
- **[Connect GitHub](https://poseidon.codes/self-host/github/)** — a GitHub App whose key only the gateway holds: per-vessel git tokens and draft PRs opened as each chat's author, with or without an inbound webhook.

## How it works

```mermaid
flowchart LR
  web[Dashboard] --> gw
  gw[gateway] -- creates / wakes --> cr[(Vessel CR)]
  cr -- reconciled by --> op[operator]
  op -- runs --> pod[vessel pod<br/>agent in tmux]
  pod -- /agent/* callbacks --> gw
  gw -. browser terminal .-> pod
```

| Piece | Job |
|---|---|
| **gateway** | Public HTTPS: the dashboard, OIDC auth, and the `/agent/*` routes a vessel calls back on. Hosts core and out-of-tree feature modules. |
| **operator** | Reconciles `Vessel` CRs: creates, sleeps and wakes pods. |
| **vessel** | One pod per session: the agent in tmux, reachable from the dashboard's browser terminal. Idle pods sleep; the PVC stays. |
| **packs** | Skills, rules and MCP servers layered platform → org → user, assembled into each vessel's workspace. |

Full documentation lives at **[poseidon.codes](https://poseidon.codes)** (source in [`website/`](./website/), agent-readable index at [`/llms.txt`](https://poseidon.codes/llms.txt)); contributor design notes are in [AGENTS.md](./AGENTS.md) and [docs/design/](./docs/design/).

## Security model in four lines

1. **The agent is assumed to be prompt-injectable.** Safety comes from where credentials live, pod and network boundaries, and server-side approval, never from asking the model to behave.
2. **Vessels hold read-only credentials.** A production change is a script the agent proposes. A person approves its exact bytes (hash-pinned), and it runs once in a separate pod the agent can't reach.
3. **Pull requests open server-side as the person who asked.** The GitHub App key stays in the gateway, and vessels get short-lived, per-vessel git tokens.
4. **Harden before production.** Defaults favour a quick start (open egress, the owner's model key in the pod); the [hardened values profile](https://poseidon.codes/reference/security-and-architecture/#hardened-values-profile) tightens them, and [Security & architecture](https://poseidon.codes/reference/security-and-architecture/) maps what a vessel can reach.

## Build on it without forking

| Seam | What you plug in | Where |
|---|---|---|
| **Packs** | Team rules, skills and MCP servers, versioned and pinned per session | [Packs & context](https://poseidon.codes/concepts/packs-and-context/) |
| **Org image** | Your toolchain, CLIs and certificates on top of `poseidon-core-os` | [Org image](https://poseidon.codes/self-host/org-image/) |
| **Harness** | Another agent CLI, as a pane or protocol harness declared by a module | [Add your own harness](https://poseidon.codes/concepts/harnesses-and-modules/#add-your-own-harness-pane-or-protocol) |
| **Module** | Go routes, workers, Postgres schema and dashboard pages, compiled into your own gateway | [Extending Poseidon](https://poseidon.codes/extend/extending-poseidon/) |
| **Automation** | A CI job or scheduler starts sessions through a small module that receives a signed webhook and calls the spawner | [Automating Poseidon](https://poseidon.codes/extend/extending-poseidon/#automating-poseidon) |

## Project status

Poseidon is maintained by [Rapidata](https://www.rapidata.ai), where everyone uses it for their daily work. It is pre-1.0 and every merge to `main` cuts a release: pin one tag for everything and read the [upgrade policy](https://poseidon.codes/self-host/kubernetes-helm/#project-status-and-upgrade-policy) before upgrading. [Sizing and cost](https://poseidon.codes/self-host/kubernetes-helm/#sizing-and-cost) shows what it takes to run.

## Develop

**Needs:** Go (version in [`go.mod`](./go.mod)), Node + npm for the dashboard,
Docker with buildx, and `kubectl` against a cluster for gateway/operator work.

| To work on | Run |
|---|---|
| The dashboard, no backend | `cd frontend && npm install && npm run dev:mock` |
| The dashboard against a local gateway on `:8080` | `cd frontend && npm run dev` |
| The gateway locally (needs Postgres + kubeconfig; no auth, local dev only) | `docker compose up -d gateway-db` then `DATABASE_URL=postgres://poseidon:poseidon@localhost:5432/poseidon?sslmode=disable POSEIDON_AUTH_DISABLED=true POSEIDON_MODULES_ENABLED=browser,claude,dump,github,mcp,memory,openrouter,splits,threads,transcripts,write-runs go run ./gateway/cmd` (run `cd frontend && npm run build` once first to serve the embedded dashboard) |
| A vessel image, locally | `cp vessel/.env.example vessel/.env` (optional overrides), then `docker buildx bake core-composite --load && docker tag poseidon-core-composite:ci poseidon-vessel-composite:ci` (the example org image on the platform, under the name `docker-compose.yml` runs) |
| The operator, against your kubeconfig | `make run` |
| Public docs site (`website/`) | `cd website && npm install && npm run dev` |
| Skills and rules | [`.claude/skills/develop-poseidon-skill/`](./.claude/skills/develop-poseidon-skill/SKILL.md) |
| A new feature module | [`.claude/skills/add-module/`](./.claude/skills/add-module/SKILL.md) |

Before pushing:

```bash
go test ./...
make lint lint-shell
cd frontend && npm test && npm run build
```

After editing `api/v1alpha1/*_types.go`, run `make manifests generate` and copy
`config/crd/bases/poseidon.codes_vessels.yaml` into
`helm/poseidon/templates/crds/vessel-crd.yaml`.

Env vars for the gateway and operator are in
[`.env.example`](./.env.example); chart defaults in
[`helm/poseidon/values.yaml`](./helm/poseidon/values.yaml).

## Where things live

| Path | What it is |
|---|---|
| `gateway/` | The gateway; `gateway/modules/` holds core's compiled-in feature modules (listed in `gateway/modules/all/core.go`). |
| `frontend/` | React + Vite dashboard, embedded into the gateway at build time. |
| `operator/` | The Kubernetes operator (the `Vessel` reconciler). |
| `cmd/` | `poseidon-init` (in-pod bootstrap), `poseidon-runner` (write-run runner), `poseidon-dind-net`. |
| `vessel/`, `images/`, `examples/org/` | What a vessel pod runs, its base images, and the smallest org image. |
| `api/v1alpha1/` | The `Vessel` CRD types. |
| `pkg/` | Shared libraries, including the module contract (`pkg/moduleapi`) and the agent-harness boundary (`pkg/harness`). |
| `packs/platform/`, `packs/modules/` | Platform and module packs. Org and user packs live in the pack store (dashboard › Settings › What sessions get). |
| `helm/poseidon/` | The production Helm chart. |
| `docs/design/` | One note per design decision. |
| `website/` | Public documentation site (Astro Starlight). |

## License

Poseidon is maintained by [Rapidata](https://www.rapidata.ai).
Copyright 2026 Rapidata AG. Licensed under the MIT License, see [`LICENSE`](./LICENSE).
Third-party notices: [`NOTICE`](./NOTICE).
Trademarks: [`TRADEMARKS.md`](./TRADEMARKS.md).
