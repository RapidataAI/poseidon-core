# sqlc queries

`.sql` files here hold the named queries sqlc compiles into type-safe Go in
`../sqlc`. The schema sqlc reads is the golang-migrate migration set in
`../migrations` (see `/sqlc.yaml`). Regenerate with `sqlc generate` from the
repo root after adding a query or migration.

Keep a query here only while something calls it. An alternate lookup that no
caller reaches (a by-id twin of a by-email query, a broad update a narrower one
replaced) still compiles and still reads as supported API, so it costs a future
reader a search to discover it is not.
