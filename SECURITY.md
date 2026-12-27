# Security Policy

## Supported Versions

Security fixes are released on the latest `v0.2.x` tag from `main`.

## Reporting a Vulnerability

Do **not** open a public GitHub issue for security vulnerabilities.

Report privately via [GitHub Security Advisories](https://github.com/RapidataAI/poseidon-core/security/advisories/new).

Include a clear description of the issue, affected component or version, reproduction steps or proof of concept, and potential impact. We aim to acknowledge reports promptly and coordinate disclosure once a fix is available.

## Security Model & Boundaries

- **Gateway vs. vessels:** long-lived write credentials, OAuth client secrets, and gateway/write database credentials stay on the gateway or runner; vessels authenticate with per-vessel bearer tokens (minted per Vessel and revoked when deleted) and receive only their owner's scoped secrets in memory (`/run/poseidon/env`).
- **Authentication:** production deployments must enable OIDC (`gateway.oidc.enabled=true`). Nobody holds a role by default: a person signed in by your IdP sees the no-access page until a `PoseidonRoleBinding` names them or one of their IdP groups, or `gateway.authz.admins` lists them.
- **Unauthenticated dashboard:** the chart refuses `ingress.enabled` unless `gateway.oidc.enabled` or `gateway.localAuth.enabled` is on, and the gateway refuses to start with neither unless `POSEIDON_AUTH_DISABLED=true`.
- **File dump:** any signed-in person, and any vessel by its bearer token, can read every non-public dump object at its URL; ownership scopes only writes.
- **Session cookies on vessel subdomains:** the dashboard session cookie is `__Host-Http-poseidon_session` (host-only, and no page script can set it), so no vessel host, port exposure or module host receives it, `sso: false` ones included. An SSO vessel host gets its own host-only cookie, bound to that host and to the session (logout ends it), through a 30-second single-use ticket that `/auth/login` mints after the vessel access check and `/auth/verify` spends at `/__poseidon/auth` before the pod sees it; `/auth/verify` then strips Poseidon's cookies before forwarding. `/sessions/<id>/` on the gateway proxies nothing, it only redirects a ready vessel to its subdomain. On Envoy deployments, `/auth/verify` forwards a short-lived (10m), vessel-bound, non-renewable `X-Poseidon-Wake-Auth` token accepted only on `/__poseidon/wake` (never minting pod-auth) so Envoy's internal 502–504 redirect still identifies the viewer; the vessel pod sees that header on forwarded requests, scoped strictly to its own wake page. Cookies other services set on a parent domain of `SESSION_BASE_DOMAIN` still reach `sso: false` ports; keep such cookies off that domain if untrusted code may run there.
- **Raw TCP exposures** (`ingress.envoy.tcp`, off by default) have no sign-in: whoever reaches their address can connect to the vessel's port, other vessels included where their egress allows it, as with an `sso: false` port. Keep the address on a private network. They answer on one shared host apart from every host that signs people in, because browsers send a host's cookies to every port. A web page served there shares its cookies with every other vessel's TCP port. A port is reserved until its exposure is withdrawn or the vessel deleted; after that another vessel can get it, so do not leave clients with saved passwords pointing at one.
- **Docker-in-Docker sidecar:** by default (`vessel.dind.mode: gvisor`) a vessel pod runs in a gVisor sandbox, so root in its `docker:dind` sidecar is root of the sandbox kernel, not the node. `vessel.dind.mode: privileged` makes it root on the node: use it only where no `gvisor` RuntimeClass exists, on an isolated node pool.
- **Session network:** session pods admit connections only from the gateway and the Envoy proxy (`poseidon-session-web-access`), and reach the release and session namespaces only on the gateway's port, the trace collector and what `extraEgress` or a module adds (`poseidon-session-egress`); the internet, the kube API, node IPs and every other namespace's pods and Services stay open (`egressExceptCIDRs` cuts IP ranges, not the namespace rule); the cloud metadata server is cut unless `sessions.networkPolicy.blockMetadataServer` is false. On a CNI whose `ipBlock` also matches pod IPs (Calico), list the pod CIDR in `sessions.networkPolicy.egressExceptCIDRs`.
- **Vessel kubectl:** `vesselRBAC.kubectlReadOnly` (off by default) gives vessels cluster-wide read on pods, ConfigMaps, Services and workloads in every namespace, so env literals in pod specs and ConfigMap values become readable.
- **Write runs:** destructive or write-capable operations execute only through approval-gated write runs pinned to exact script bytes (`docs/design/write-access.md`).

## Verifying Release Artifacts

Public releases publish Sigstore-signed SLSA build provenance attestations alongside SPDX SBOMs and `SHA256SUMS`:

```bash
# Verify a released container image
gh attestation verify "oci://ghcr.io/rapidataai/poseidon-core-gateway:<tag>" \
  --repo RapidataAI/poseidon-core

# Verify a downloaded Helm chart tarball from GitHub Releases
gh attestation verify "poseidon-<version>.tgz" \
  --repo RapidataAI/poseidon-core
```
