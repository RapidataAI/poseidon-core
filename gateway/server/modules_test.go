package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/all"
	"github.com/RapidataAI/poseidon-core/gateway/server/servertest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Core's modules boot beside core's Inbox and chat point on the real host and answer their own paths;
// gateway/integrationtest boots them the same way.
func TestCompiledModulesMountOnTheRealHost(t *testing.T) {
	cfg := servertest.Config{Modules: all.Core(), Core: servertest.OpenCore(t)}
	cfg.Services.Inbox, cfg.Services.Chats = servertest.NewInbox(), servertest.NewChatPoint(nil)
	mux := servertest.Mount(t, cfg)
	for path, want := range map[string]string{
		"/api/modules":    `{"id":"memory","title":"Memory","owners":["@LucStr"],"enabled":true,"status":"ok"}`,
		"/api/notes":      "spa",
		"/api/sessions/x": "spa",
	} {
		rec := servertest.Do(mux, http.MethodGet, path, "a@example.com", nil)
		if got := strings.TrimSpace(rec.Body.String()); !strings.Contains(got, want) || rec.Code != http.StatusOK {
			t.Errorf("%s = %d %s, want %s", path, rec.Code, got, want)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/modules", nil))
	if strings.Contains(rec.Body.String(), `"status":"failed"`) {
		t.Errorf("a compiled-in module failed next to core's routes: %s", rec.Body)
	}
}

type pathProbeModule struct {
	id    string
	paths moduleapi.Paths
}

func (m pathProbeModule) Manifest() moduleapi.Manifest {
	return moduleapi.Manifest{ID: m.id, Title: m.id, Owners: []string{"@test"}, Paths: m.paths}
}

func (m pathProbeModule) Provision(context.Context, moduleapi.Host) error { return nil }

func TestServertestEnforcesReservedGatewayPaths(t *testing.T) {
	mods := []moduleapi.Module{
		pathProbeModule{
			id: "github-probe",
			paths: moduleapi.Paths{
				Dashboard: []string{"/api/user/credentials/github"},
				Page:      []string{"/auth/github/callback"},
			},
		},
		pathProbeModule{
			id:    "reserved-probe",
			paths: moduleapi.Paths{Public: []string{"/assets"}},
		},
	}
	gw := servertest.Mount(t, servertest.Config{Modules: mods})
	if !slices.Contains(gw.RunningIDs(), "github-probe") {
		t.Errorf("github-probe failed to mount: failed=%v", gw.FailedIDs())
	}
	if !slices.Contains(gw.FailedIDs(), "reserved-probe") {
		t.Errorf("reserved-probe mounted despite claiming reserved path /assets")
	}
}

type sharedKeyModule struct{ key string }

func (m sharedKeyModule) Manifest() moduleapi.Manifest {
	return moduleapi.Manifest{ID: "shared-probe", Title: "Probe", Owners: []string{"@test"},
		Shared: moduleapi.SharedRoutes{Capabilities: []moduleapi.SharedCapability{{Name: m.key, Bare: true, Title: "Probe"}}}}
}

func (sharedKeyModule) Provision(context.Context, moduleapi.Host) error { return nil }

// The build's probe refuses what the gateway's boot would: two modules storing one shared-vessel setting.
func TestCheckModulesRefusesASharedSettingTwice(t *testing.T) {
	for key, wantErr := range map[string]bool{"write-runs": true, "probe-only": false} {
		if err := CheckModules(append(all.Core(), sharedKeyModule{key})); (err != nil) != wantErr {
			t.Errorf("key %s: CheckModules = %v, want error %v", key, err, wantErr)
		}
	}
}
