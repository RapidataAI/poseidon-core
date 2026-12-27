package moduleapi

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

// PackMCPIndex lists the MCP servers packs ship, with the precedence poseidon-init renders
// them by, so a module and the pod agree on every server id.
type PackMCPIndex interface {
	// ForVessel is the servers vessel's pinned packs ship, by id; ok is false for no such vessel.
	ForVessel(ctx context.Context, vessel string) (servers map[string]mcpspec.Server, ok bool, err error)
	// ForUser is the servers userID's next session would get: their newest packs.
	ForUser(ctx context.Context, userID string) (map[string]mcpspec.Server, error)
}

// SecretsResolver tells a module which env vars a person's sessions and write runs get from their
// layered secrets (their own and the org's). Only RunEnv returns a value.
type SecretsResolver interface {
	// Names is every env var name userID's sessions get a non-empty value for.
	Names(ctx context.Context, userID string) (map[string]bool, error)
	// RunSecrets is every name userID's write runs get a value of their own for, without values.
	RunSecrets(ctx context.Context, userID string) ([]RunSecret, error)
	// RunEnv is what userID's write run gets: their session secrets, each replaced by its run value if set.
	RunEnv(ctx context.Context, userID string) (map[string]string, error)
}

// RunSecret is one name whose run value approved write runs get. ReplacesSession says the person's
// sessions hold the same name with another value, which the run gets in its place.
type RunSecret struct {
	Name            string `json:"name"`
	Layer           string `json:"layer"`
	ReplacesSession bool   `json:"replacesSession"`
}
