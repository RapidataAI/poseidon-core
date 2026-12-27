// Package mongo provides the optional mongo:write write-run capability backed by a mounted MONGODB_URI secret.
package mongo

import (
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

const (
	// CapWrite grants scoped write access to a named MongoDB database ("mongo:write-><db>").
	CapWrite = "mongo:write"
	// ScopeAllowlistEnv is the comma-separated allowlist of grantable database scopes.
	ScopeAllowlistEnv = "POSEIDON_RUN_MONGO_WRITE_DBS"
)

// Definition describes the mongo:write capability.
var Definition = writerunsapi.Definition{
	Name:              CapWrite,
	Scope:             writerunsapi.ScopeRequired,
	Phase:             1,
	Summary:           "update/insert documents in the named DB",
	NeverDoes:         "dropDatabase, index changes, admin",
	EnvKeys:           []string{"MONGODB_URI"},
	ScopeAllowlistEnv: ScopeAllowlistEnv,
}

// Settings are what the provider reads, for write-runs' manifest (writeruns.WithProvider).
var Settings = []moduleapi.Setting{{Env: ScopeAllowlistEnv, Kind: moduleapi.SettingList}}

// New returns the optional mongo:write capability provider.
func New(getenv func(string) string) writerunsapi.Provider {
	return writerunsapi.NewStaticProvider(getenv, Definition)
}
