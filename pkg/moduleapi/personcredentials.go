package moduleapi

import (
	"context"
	"errors"
)

// PersonCredentials keeps a module's keys in each person's credential Secret, which core's own
// credentials share, so a grant made before the module existed stays where it is. Every key starts
// with "<module id>-"; core refuses any other, and any key a core credential kind uses.
type PersonCredentials interface {
	// ByUser is the module's keys of userID; empty when they have none.
	ByUser(ctx context.Context, userID string) (map[string][]byte, error)
	// BySecret is the module's keys in the credential Secret a vessel's CredentialRef names, and whose
	// it is; ok is false for a name that is no person's credential Secret.
	BySecret(ctx context.Context, name string) (userID string, keys map[string][]byte, ok bool, err error)
	// Mutate edits userID's keys in the map fn gets, creating their Secret when fn leaves a key; it
	// reads again and retries on a conflicting write.
	Mutate(ctx context.Context, userID string, fn func(keys map[string][]byte) error) error
}

var (
	// ErrCredentialKey is a key outside the module's prefix, or one a core credential uses.
	ErrCredentialKey = errors.New("moduleapi: a credential key outside the module's prefix")
	// ErrNoPersonCredentials is a person with no credential Secret.
	ErrNoPersonCredentials = errors.New("moduleapi: no credential secret for that person")
)

// CredentialsOverlay adds a module's top-level keys to GET /api/user/credentials, as its caller sees them.
type CredentialsOverlay struct {
	// Keys are permanent wire keys; boot fails on a key core serves or another module's key.
	Keys []string
	// Read returns the keys for v; a nil value leaves the key out. An error leaves all of them out.
	Read func(ctx context.Context, v Viewer) (map[string]any, error)
}

// CredentialsPoint is where a module adds to the person's credential status.
type CredentialsPoint interface {
	// Overlay adds keys to GET /api/user/credentials. Provision only.
	Overlay(CredentialsOverlay)
}
