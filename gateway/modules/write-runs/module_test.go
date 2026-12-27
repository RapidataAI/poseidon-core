package writeruns

import (
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

var person = &moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard, UserID: "riley@example.com", Email: "riley@example.com", Name: "Riley"}

// The module serves every surface it declares, sweeps, gives every vessel the runner sidecar
// and claims its decision prompts as relay echoes.
func TestProvisionRegistersItsSurfaces(t *testing.T) {
	host := moduletest.New(t, New())
	routes := map[string]moduletest.Route{}
	for _, r := range host.Routes() {
		routes[r.Pattern] = r
	}
	for pattern, quiet := range map[string]string{
		"/agent/run/propose": "renders as a run approval card", "/agent/run/status": "read", "/agent/run/capabilities": "read",
	} {
		if got, ok := routes[pattern].Note.QuietReason(); !ok || got != quiet {
			t.Errorf("%s is quiet %q, want %q as core had it", pattern, got, quiet)
		}
	}
	if routes["/agent/run/start"].Note.Describer() == nil {
		t.Error("/agent/run/start posts no note")
	}
	for _, p := range []string{"/runner/claim", "/runner/report"} {
		if routes[p].Surface != moduleapi.SurfaceSidecar {
			t.Errorf("%s is on %q, want the sidecar surface", p, routes[p].Surface)
		}
	}
	if w := host.Workers(); !slices.Equal(w, []string{"sweeper"}) {
		t.Errorf("workers = %v, want the sweeper", w)
	}

	if src := host.InboxSources(); len(src) != 1 || src[0].Bucket() != (moduleapi.InboxBucket{Key: "writeRuns", Kind: "write_run", Order: 20}) {
		t.Fatalf("inbox buckets = %v, want writeRuns/write_run at 20", src)
	}
	ov := host.SessionOverlays()
	if len(ov) != 1 || !slices.Equal(ov[0].Keys, []string{"pendingRuns"}) || !ov[0].Pending {
		t.Fatalf("overlays = %+v, want one Pending pendingRuns", ov)
	}

	if !host.CreateVessel("session-a", "riley@example.com").Runner {
		t.Error("a vessel created while the module is on has no runner sidecar")
	}
	// A decision's prompt is dropped as a transcript echo; a typed turn is kept.
	if !host.RelayEcho("Run #547 (enforce-validation-first-poc-v2) was approved by a@example.com.") || host.RelayEcho("Run #547 again please") {
		t.Error("run decision prompts must be relay echoes and nothing else")
	}
}
