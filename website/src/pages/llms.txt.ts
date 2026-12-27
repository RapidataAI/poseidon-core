import type { APIRoute } from 'astro';

export const prerender = true;

export const GET: APIRoute = ({ site }) => {
  const origin = (site?.toString() || 'https://poseidon.codes').replace(/\/$/, '');
  const base = (import.meta.env.BASE_URL || '/').replace(/\/$/, '');
  const url = (path: string) => `${origin}${base}/${path.replace(/^\//, '')}`;

  const body = `# Poseidon Documentation

> Poseidon is an MIT-licensed, Kubernetes-native control plane for engineering agents. Every task gets an isolated pod with a persistent PVC, Docker-in-Docker sidecar, versioned org packs, and approval-gated production write runs. Bring your own subscriptions—no token resale, no vendor cloud.

## Start Here
- [What Poseidon Is & Who It's For](${url('start/why-poseidon/')}): Positioning, a comparison with local agent wrappers, hosted cloud agents and cloud dev environments, and the three ways to run Poseidon.
- [How Poseidon Works](${url('start/how-it-works/')}): Architecture overview across dashboard, gateway, operator, vessels, and packs.
- [Quickstart: Try Poseidon Locally](${url('start/quickstart/')}): Local evaluation only. Boot Poseidon on kind, minikube, or Docker Desktop with bundled Postgres and a local admin login; nothing carries over to a team deployment.

## Deploy for Your Team
- [Deploy for Your Team](${url('self-host/kubernetes-helm/')}): Production, step by step: deployment repo from poseidon-starter, CI-built org image, namespace and Secrets, one values file, Helm or Argo CD install, org pack, upgrades, sizing, and troubleshooting.
- [Customize Your Org Image](${url('self-host/org-image/')}): Layer Claude Code, team toolchains, boot hooks, and which.golden onto poseidon-core-os, and build it in CI.

## Core Concepts
- [Vessels, Chats & Lifecycle](${url('concepts/vessels-and-chats/')}): Pod lifecycle, PVC receipts, scale-to-zero sleep, and automatic wake.
- [Identity, Credentials & Pull Requests](${url('concepts/identity-and-access/')}): OIDC auth, RBAC roles, personal provider credentials, and user-attributed PRs.
- [Packs, Secrets, MCP & Memory](${url('concepts/packs-and-context/')}): Layered platform/module/org/user packs, snapshot pinning, and approval gates.
- [Approval-Gated Write Runs](${url('concepts/write-runs/')}): Read-only vessel pods with human-approved, double-linted one-shot runner pods.
- [Fleets & Task Splitting](${url('concepts/fleets-and-splits/')}): Multi-repo flagship and child vessel decomposition.
- [Harnesses & Feature Modules](${url('concepts/harnesses-and-modules/')}): Built-in modules and the pluggable agent harness contract.

## Working with Poseidon & Extending
- [From Prompt to Merged PR](${url('guides/from-prompt-to-pr/')}): End-to-end daily engineering workflow.
- [Managing Packs, Write Runs & Fleets](${url('guides/packs-runs-and-fleets/')}): Operating org packs, approvals, and multi-repo rollouts.
- [Extending Poseidon](${url('extend/extending-poseidon/')}): Build out-of-tree Go gateway modules and React dashboard tabs without forking core.
- [Developing Poseidon Locally](${url('extend/local-development/')}): Contributor setup for gateway, operator, and dashboard.

## Reference
- [Security Model & Architecture](${url('reference/security-and-architecture/')}): Trust boundaries, DinD/gVisor isolation, network policies, and attestation.
- [Glossary](${url('reference/glossary/')}): Canonical Poseidon terminology.

## Repositories
- Core: https://github.com/RapidataAI/poseidon-core
- Starter template: https://github.com/RapidataAI/poseidon-starter
`;

  return new Response(body, {
    headers: {
      'Content-Type': 'text/plain; charset=utf-8',
    },
  });
};
