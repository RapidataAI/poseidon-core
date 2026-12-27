package moduleapi

import (
	"context"
	"errors"
)

// SecretVault keeps a module's per-person secrets (an OAuth grant) as Secrets in the gateway's
// namespace, which no pod mounts; one it did not write for this module is ErrVaultForeign, untouched.
type SecretVault interface {
	// Get returns kind's entry for userID; ok is false when there is none.
	Get(ctx context.Context, kind, userID string) (e VaultEntry, ok bool, err error)
	// Put creates e when its Version is "" and otherwise replaces the entry the Get that set
	// Version returned; ErrVaultConflict when that entry changed or appeared since.
	Put(ctx context.Context, e VaultEntry) error
	// Delete removes kind's entry for userID; deleting nothing is no error.
	Delete(ctx context.Context, kind, userID string) error
}

// VaultEntry is one person's secret of one kind (for an MCP grant, the server id). Kind is
// lower-cased into the Secret's name, so two kinds differing only in case collide (foreign).
type VaultEntry struct {
	Kind   string
	UserID string
	Data   map[string][]byte
	// Version is opaque: Get sets it, Put checks it.
	Version string
}

var (
	// ErrVaultConflict is a Put racing another writer of the same entry: read it again.
	ErrVaultConflict = errors.New("moduleapi: the vault entry changed since it was read")
	// ErrVaultForeign is a Secret under the entry's name that this module's vault did not write.
	ErrVaultForeign = errors.New("moduleapi: a secret the vault did not write holds that name")
)
