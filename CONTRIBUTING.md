# Contributing

## Prerequisites

- Go (version in [`go.mod`](./go.mod))
- Node.js 24 and npm (for `frontend/`)
- Docker with Buildx (for vessel images and DB-backed tests)
- Helm 3 (`v3.19.0+`) for chart checks

Read [`AGENTS.md`](./AGENTS.md) and [`docs/design/`](./docs/design/) before making architectural changes.

## Local Development

- **Dashboard (mocked):** `cd frontend && npm install && npm run dev:mock`
- **Gateway + Postgres:** `docker compose up -d gateway-db`, then run `go run ./gateway/cmd` with `DATABASE_URL`, `POSEIDON_MODULES_ENABLED` and `POSEIDON_AUTH_DISABLED=true` (no auth: local only) (see [`README.md`](./README.md#develop) and [`.env.example`](./.env.example)).
- **Operator:** `make run` against your current kubeconfig.
- **Vessel images:** `docker buildx bake core-composite --load`

After editing `api/v1alpha1/*_types.go`, run `make manifests generate` and copy `config/crd/bases/poseidon.codes_vessels.yaml` into `helm/poseidon/templates/crds/vessel-crd.yaml`.

## Running Tests & Checks

```bash
# Go unit tests, codegen checks, linters, and vulnerability scan
make test
make sqlc-diff lint lint-shell vulncheck

# DB-backed integration tests
docker run -d -e POSTGRES_PASSWORD=pw -p 55432:5432 postgres:17
POSEIDON_TEST_DATABASE_URL="postgres://postgres:pw@localhost:55432/poseidon_test?sslmode=disable" \
  PGPASSWORD=pw ./hack/dbtests.sh

# Repo hygiene and Helm chart checks
./hack/check-docs-sync.sh
./hack/check-env-example.sh
./hack/check-context-budget.sh
./hack/check-packs-platform-only.sh
helm lint helm/poseidon --set gateway.packs.org=example --set gateway.publicURL=https://poseidon.example

# Frontend build, lint, unit tests, and Storybook checks
cd frontend && npm ci && npm run build && npm run lint && npm test
```

Note: `make vulncheck` runs `govulncheck ./...` against `vuln.go.dev` on pull requests (not on `main` release builds).

## Pull Request Process

1. Branch from `main` using Angular-style conventional commit names: `<type>(<scope>)/<kebab-description>` (for example `fix(packs)/seed-empty-org-pack`).
2. Write commit messages and PR titles as `<type>(<scope>): <description>` (`feat`, `fix`, `refactor`, `perf`, `docs`, `test`, `build`, `ci`, `chore`, `revert`).
3. Keep PRs focused, open as a draft first, explain **why** the change is needed, and ensure all CI checks pass before requesting review.
4. Follow the testing conventions in [`AGENTS.md`](./AGENTS.md#writing-tests) (extend existing table tests instead of adding duplicate top-level tests).

## License and DCO

Poseidon is licensed under MIT ([`LICENSE`](./LICENSE)); contributions are accepted under the
same license. Every commit must carry a
[Developer Certificate of Origin](https://developercertificate.org/) sign-off by its author:

```bash
git commit -s -m "fix(gateway): …"   # adds: Signed-off-by: Your Name <you@example.com>
```

By signing off you certify the DCO 1.1: you wrote the change or have the right to submit it under
the project's license. CI (`hack/check-dco.sh`) fails a pull request with an unsigned commit.
GitHub App bots are exempt, and a deployment may exempt its own automation accounts through the
`DCO_EXEMPT_AUTHORS` repository variable; the person who opens a pull request containing such
commits signs off for them in the pull request.

Using the project's name or its maintainer's marks: see [`TRADEMARKS.md`](./TRADEMARKS.md).
