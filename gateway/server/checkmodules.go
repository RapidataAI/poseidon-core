package server

import (
	"io"
	"log/slog"

	"github.com/RapidataAI/poseidon-core/gateway/internal/modhost"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// CheckModules refuses a module set the gateway would refuse at boot: an invalid manifest, an id compiled in
// twice, overlapping routes, agent ids, profiles, credential keys or shared-vessel settings, or a Requires cycle.
// No module provisions.
func CheckModules(mods []moduleapi.Module) error {
	_, err := modhost.New(modhost.Config{Modules: mods, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	return err
}
