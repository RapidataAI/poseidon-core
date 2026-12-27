// Package threads is the Threads module: comment threads other modules open on what they show,
// stored once and answered by the chat's agent. It offers its Store as threadsapi.ServiceName.
package threads

import (
	"context"
	"embed"
	"io/fs"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/threadsapi"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ID names the module's schema, Helm key and the requirement of the modules built on it.
const ID = threadsapi.ModuleID

type module struct{}

// New returns the Threads module.
func New() moduleapi.Module { return module{} }

func (module) Manifest() moduleapi.Manifest {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return moduleapi.Manifest{
		ID:         ID,
		Title:      "Threads",
		Owners:     []string{"@LucStr"},
		Migrations: files,
	}
}

func (module) Provision(_ context.Context, h moduleapi.Host) error {
	threadsapi.Offer(h.Services(), NewStore(h.DB()))
	return nil
}
