## Why
Explain why this change is needed (not just what changed).

## Changes
-

## Verification
- [ ] `go test ./...`
- [ ] `make lint lint-shell`
- [ ] `cd frontend && npm test && npm run build` (if dashboard touched)
- [ ] `make manifests generate` + Helm CRD copy (if `api/v1alpha1` touched)
