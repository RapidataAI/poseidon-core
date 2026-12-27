package modhost

import (
	"context"
	"errors"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// A provisioned module's create and stop hooks run on core's paths; a failed module's never do.
func TestModuleVesselHooks(t *testing.T) {
	var heard []string
	hooksOf := func(id string, fail bool) fakeModule {
		return fakeModule{man: manifest(id, moduleapi.Paths{}), provision: func(h moduleapi.Host) error {
			h.Vessels().OnCreate(func(c *moduleapi.VesselCreate) { c.Runner = true })
			h.Vessels().OnStop(func(_ context.Context, v string) { heard = append(heard, id+":"+v) })
			if fail {
				return errors.New("boom")
			}
			return nil
		}}
	}
	for _, mods := range [][]moduleapi.Module{{hooksOf("ok", false), hooksOf("bad", true)}, {hooksOf("bad", true)}} {
		heard = nil
		hooks := &vesselhooks.Hooks{Log: quiet}
		h, err := newListed(Config{Modules: mods, Log: quiet})
		if err != nil {
			t.Fatal(err)
		}
		h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Vessels: hooks})
		hooks.Seal()
		want := len(mods) == 2
		if got := hooks.New(t.Context(), vesselspec.Defaults{}, vesselspec.Options{Name: "s"}).Spec.RunnerEnabled; got != want {
			t.Fatalf("modules %d: RunnerEnabled = %v, want %v", len(mods), got, want)
		}
		hooks.Stopped(context.Background(), "session-x")
		if want && (len(heard) != 1 || heard[0] != "ok:session-x") || !want && len(heard) != 0 {
			t.Fatalf("modules %d: heard %v; want only the provisioned module", len(mods), heard)
		}
	}
}
