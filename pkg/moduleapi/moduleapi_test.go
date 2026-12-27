package moduleapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

func valid() Manifest {
	return Manifest{ID: "feature-requests", Title: "Feature requests", Owners: []string{"@owner"},
		Paths: Paths{Dashboard: []string{"/api/feature-requests"}, Agent: []string{"/agent/feature-requests"},
			Webhook: []string{"/webhook/feature-request"}}}
}

// withSurfaces adds a page (beside the dashboard prefix), a public, a sidecar prefix and a host env.
func withSurfaces() Manifest {
	m := valid()
	m.Paths.Page = []string{"/auth/feature-requests/callback"}
	m.Paths.Public = []string{"/dump"}
	m.Paths.Sidecar = []string{"/runner"}
	m.HostEnv = []string{"POSEIDON_DUMP_PUBLIC_URL"}
	return m
}

func TestManifestValidate(t *testing.T) {
	if err := withSurfaces().Validate(); err != nil {
		t.Fatal(err)
	}
	withCaps := withSurfaces()
	withCaps.LegacyCredentialKeys = []string{"GITHUB_TOKEN"}
	withCaps.Capabilities = []CapabilityRule{
		{Capability: Capability(withCaps.ID + ".export_all"), MinRole: RoleMember},
		{Capability: Capability(withCaps.ID + ".read"), Allow: func(Roles) bool { return true }},
	}
	withCaps.Permissions = []PermissionRule{{Permission: Permission(withCaps.ID + ".export"), Title: "Export", DefaultRole: RoleAdmin, Scoped: true}}
	withCaps.Access = Access{View: RoleMember, Routes: map[string]Permission{"POST /api/x": Permission(withCaps.ID + ".export")}}
	if err := withCaps.Validate(); err != nil {
		t.Fatal(err)
	}
	if s := valid().Schema(); s != "feature_requests" {
		t.Fatalf("schema = %q", s)
	}
	for name, mutate := range map[string]func(*Manifest){
		"empty legacy cred key":      func(m *Manifest) { m.LegacyCredentialKeys = []string{""} },
		"shared route off its paths": func(m *Manifest) { m.Shared.Checked = []string{"GET /agent/elsewhere"} },
		"shared route twice": func(m *Manifest) {
			m.Shared.Allowed, m.Shared.Checked = []string{m.Paths.Agent[0]}, []string{m.Paths.Agent[0]}
		},
		"shared route overlapping": func(m *Manifest) {
			m.Shared.Allowed, m.Shared.Checked = []string{m.Paths.Agent[0]}, []string{"POST " + m.Paths.Agent[0]}
		},
		"shared prefix without why": func(m *Manifest) { m.Shared.AllowedUnder = map[string]string{m.Paths.Agent[0]: " "} },
		"shared prefix with a method": func(m *Manifest) {
			m.Shared.AllowedUnder = map[string]string{"GET " + m.Paths.Agent[0]: "reads"}
		},
		"allowed catch-all": func(m *Manifest) { m.Shared.Allowed = []string{m.Paths.Agent[0] + "/"} },
		"gate without capability": func(m *Manifest) {
			m.Shared.Gated = map[string]string{"POST " + m.Paths.Agent[0]: "publish"}
		},
		"ceiling on a namespaced capability": func(m *Manifest) {
			m.Shared.Capabilities = []SharedCapability{{Name: "publish", Title: "Publish", Ceiling: true}}
		},
		"capability without title": func(m *Manifest) {
			m.Shared.Capabilities = []SharedCapability{{Name: "publish"}}
		},
		"refused under an allowed prefix": func(m *Manifest) {
			m.Shared.AllowedUnder = map[string]string{m.Paths.Agent[0]: "cards"}
			m.Shared.Checked = []string{"GET " + m.Paths.Agent[0] + "/token"}
		},
		"lowercase legacy cred key": func(m *Manifest) { m.LegacyCredentialKeys = []string{"github_token"} },
		"duplicate legacy cred key": func(m *Manifest) { m.LegacyCredentialKeys = []string{"GITHUB_TOKEN", "GITHUB_TOKEN"} },
		"credential kind without status key": func(m *Manifest) {
			m.CredentialKinds = []CredentialKind{{Kind: "acme", EnvKey: "ACME_KEY"}}
		},
		"credential kind on the response's own key": func(m *Manifest) {
			m.CredentialKinds = []CredentialKind{{Kind: "acme", EnvKey: "ACME_KEY", StatusKey: "canManage"}}
		},
		"credential kinds on one env key": func(m *Manifest) {
			m.CredentialKinds = []CredentialKind{{Kind: "a", EnvKey: "K", StatusKey: "hasA"}, {Kind: "b", EnvKey: "K", StatusKey: "hasB"}}
		},
		"upper-case id":           func(m *Manifest) { m.ID = "Board" },
		"id with underscore":      func(m *Manifest) { m.ID = "a_b" },
		"public":                  func(m *Manifest) { m.ID = "public" },
		"core":                    func(m *Manifest) { m.ID = "core" },
		"pg prefix":               func(m *Manifest) { m.ID = "pg-stats" },
		"information-schema":      func(m *Manifest) { m.ID = "information-schema" },
		"id over 63 bytes":        func(m *Manifest) { m.ID = strings.Repeat("a", 64) },
		"preset":                  func(m *Manifest) { m.ID = "preset" },
		"the chart's settings":    func(m *Manifest) { m.ID = "settings" },
		"unknown seam":            func(m *Manifest) { m.Seams = []Seam{"everything"} },
		"core pack feature":       func(m *Manifest) { m.ID = "exposures" },
		"image module id over 40": func(m *Manifest) { m.ID, m.Vessel = strings.Repeat("a", 41), &VesselPart{} },
		"escaped public prefix":   func(m *Manifest) { m.Paths.Public = []string{"/a%70i/private"} },
		"dotdot prefix":           func(m *Manifest) { m.Paths.Dashboard = []string{"/api/../admin"} },
		"bare agent profile":      func(m *Manifest) { m.Profiles = []Profile{{Name: m.ID + "-p", Routes: []string{"/agent"}}} },
		"no title":                func(m *Manifest) { m.Title = " " },
		"no owners":               func(m *Manifest) { m.Owners = nil },
		"owner without @":         func(m *Manifest) { m.Owners = []string{"owner"} },
		"requires itself":         func(m *Manifest) { m.Requires = []string{m.ID} },
		"dashboard outside /api":  func(m *Manifest) { m.Paths.Dashboard = []string{"/feature-requests"} },
		"agent outside /agent":    func(m *Manifest) { m.Paths.Agent = []string{"/api/x"} },
		"webhook outside":         func(m *Manifest) { m.Paths.Webhook = []string{"/hooks/x"} },
		"trailing slash":          func(m *Manifest) { m.Paths.Dashboard = []string{"/api/x/"} },
		"wildcard":                func(m *Manifest) { m.Paths.Dashboard = []string{"/api/{x}"} },
		"surface root":            func(m *Manifest) { m.Paths.Agent = []string{"/agent/"} },
		"overlapping":             func(m *Manifest) { m.Paths.Dashboard = []string{"/api/x", "/api/x/y"} },
		"sidecar under /auth/":    func(m *Manifest) { m.Paths.Sidecar = []string{"/auth/x"} },
		"sidecar inside public":   func(m *Manifest) { m.Paths.Sidecar = []string{"/dump/runner"} },
		"capability outside its module": func(m *Manifest) {
			m.Capabilities = []CapabilityRule{{Capability: "spawn_vessel", MinRole: RoleMember}}
		},
		"capability without a rule": func(m *Manifest) { m.Capabilities = []CapabilityRule{{Capability: Capability(m.ID + ".x")}} },
		"capability twice": func(m *Manifest) {
			c := CapabilityRule{Capability: Capability(m.ID + ".x"), MinRole: RoleAdmin}
			m.Capabilities = []CapabilityRule{c, c}
		},
		"permission outside its module": func(m *Manifest) {
			m.Permissions = []PermissionRule{{Permission: "core.x", Title: "X", DefaultRole: RoleMember}}
		},
		"permission without a title": func(m *Manifest) {
			m.Permissions = []PermissionRule{{Permission: Permission(m.ID + ".x"), DefaultRole: RoleMember}}
		},
		"permission without a default role": func(m *Manifest) {
			m.Permissions = []PermissionRule{{Permission: Permission(m.ID + ".x"), Title: "X"}}
		},
		"permission named view": func(m *Manifest) {
			m.Permissions = []PermissionRule{{Permission: m.ViewPermission(), Title: "X", DefaultRole: RoleMember}}
		},
		"capability named view": func(m *Manifest) {
			m.Capabilities = []CapabilityRule{{Capability: m.ViewPermission(), MinRole: RoleMember}}
		},
		"permission also a capability": func(m *Manifest) {
			m.Capabilities = []CapabilityRule{{Capability: Capability(m.ID + ".x"), MinRole: RoleMember}}
			m.Permissions = []PermissionRule{{Permission: Permission(m.ID + ".x"), Title: "X", DefaultRole: RoleMember}}
		},
		"unranked view role": func(m *Manifest) { m.Access.View = "owner" },
		"route needs an undeclared permission": func(m *Manifest) {
			m.Access.Routes = map[string]Permission{"GET /api/x": Permission(m.ID + ".x")}
		},
		"profile twice": func(m *Manifest) {
			p := Profile{Name: m.ID + "-a"}
			m.Profiles = []Profile{p, p}
		},
	} {
		m := withSurfaces()
		mutate(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	// Page prefixes live under /auth/ or a dashboard prefix; public and sidecar ones at the root.
	rootBad := []string{"/", "/api", "/api/x", "/agent", "/agent/dump", "/webhook/x", "/{x}"}
	for field, bad := range map[string][]string{
		"page":     {"/auth", "/auth/", "/api/links/go", "/callback", "/auth/x/"},
		"public":   append(rootBad, "/dump/"),
		"sidecar":  append(rootBad, "/runner/"),
		"host env": {"", "dump_url", "DUMP-URL", "https://dump.example.com", "_X"},
	} {
		for _, v := range bad {
			m := withSurfaces()
			switch field {
			case "page":
				m.Paths.Page = []string{v}
			case "public":
				m.Paths.Public = []string{v}
			case "sidecar":
				m.Paths.Sidecar = []string{v}
			default:
				m.HostEnv = []string{v}
			}
			if err := m.Validate(); err == nil {
				t.Errorf("%s %q accepted", field, v)
			}
		}
	}
}

func TestCheckRoute(t *testing.T) {
	m := withSurfaces()
	for _, tc := range []struct {
		s       Surface
		pattern string
		ok      bool
	}{
		{SurfaceDashboard, "GET /api/feature-requests", true},
		{SurfaceDashboard, "POST /api/feature-requests/{id}/graduate", true},
		{SurfaceDashboard, "/api/feature-requests/", true},
		{SurfaceDashboard, "GET /api/feature-requestsx", false},
		{SurfaceDashboard, "GET /api/other", false},
		{SurfaceDashboard, "GET example.com/api/feature-requests", false},
		{SurfaceAgent, "/api/feature-requests", false},
		{SurfaceAgent, "/agent/feature-requests/x", true},
		{SurfaceWebhook, "POST /webhook/feature-request", true},
		{SurfacePage, "/auth/feature-requests/callback", true},
		{SurfacePage, "GET /api/feature-requests/{id}/connect", true},
		{SurfacePage, "/auth/other", false},
		{SurfacePage, "/api/other/x", false},
		{SurfaceDashboard, "/auth/feature-requests/callback", false},
		{SurfacePublic, "/dump/", true},
		{SurfacePublic, "GET /dump/{key...}", true},
		{SurfacePublic, "/dumpx/", false},
		{SurfaceDashboard, "/dump/x", false},
		{SurfaceSidecar, "/runner/claim", true},
		{SurfaceSidecar, "POST /runner/report", true},
		{SurfaceSidecar, "/runnerx", false},
		{SurfaceAgent, "/runner/claim", false},
	} {
		if err := m.CheckRoute(tc.s, tc.pattern); (err == nil) != tc.ok {
			t.Errorf("%s %q: err = %v, want ok=%v", tc.s, tc.pattern, err, tc.ok)
		}
	}
}

func TestNoteDecisions(t *testing.T) {
	if (Note{}).Validate() == nil || Quiet("  ").Validate() == nil {
		t.Fatal("the zero Note and a reasonless Quiet must be refused")
	}
	d := func(AgentCall) (string, ChatAction, bool) { return "", ChatAction{}, false }
	if Noted(d).Validate() != nil || Noted(d).Describer() == nil {
		t.Fatal("Noted")
	}
	if r, ok := Quiet("read").QuietReason(); !ok || r != "read" || Quiet("read").Validate() != nil {
		t.Fatal("Quiet")
	}
	if !InHandler().IsInHandler() || InHandler().Validate() != nil {
		t.Fatal("InHandler")
	}
}

func TestViewerContext(t *testing.T) {
	if _, ok := ViewerFromContext(context.Background()); ok {
		t.Fatal("empty context has a viewer")
	}
	ctx := WithViewer(context.Background(), Viewer{Email: "a@example.com", Surface: SurfaceDashboard})
	if v, ok := ViewerFromContext(ctx); !ok || v.Email != "a@example.com" {
		t.Fatalf("viewer = %+v %v", v, ok)
	}
}

func TestInboxItemMarshalExtra(t *testing.T) {
	for _, tc := range []struct {
		name    string
		item    InboxItem
		want    string
		wantErr bool
	}{
		{"without extra", InboxItem{Kind: "draft_pr", Number: 7}, `{"kind":"draft_pr","number":7}`, false},
		{"merges extra without clobbering standard fields", InboxItem{
			Kind:  "custom",
			Title: "keep",
			RunID: 9007199254740993,
			Extra: map[string]any{"kind": "spoof", "title": "spoof", "url": "spoof", "ticketId": "ENG-42", "priority": 2},
		}, `{"kind":"custom","priority":2,"runId":9007199254740993,"ticketId":"ENG-42","title":"keep"}`, false},
		{"unencodable extra fails", InboxItem{Kind: "custom", Extra: map[string]any{"bad": make(chan int)}}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.item)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Marshal err = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && string(got) != tc.want {
				t.Fatalf("Marshal = %s, want %s", got, tc.want)
			}
		})
	}
}

// The helpers must keep the dashboard API's exact bytes.
func TestJSONHelpers(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, http.StatusNotFound, "not_found", "no such thing")
	if w.Code != 404 || w.Body.String() != `{"error":"not_found","message":"no such thing"}`+"\n" ||
		w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("WriteError = %d %q", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	WriteJSON(w, map[string]int{"n": 1})
	if w.Code != 200 || w.Body.String() != `{"n":1}`+"\n" {
		t.Fatalf("WriteJSON = %d %q", w.Code, w.Body)
	}
	var v struct{ N int }
	if err := DecodeJSON(httptest.NewRequest("POST", "/", strings.NewReader("")), &v); err != nil {
		t.Fatalf("empty body: %v", err)
	}
	if err := DecodeJSON(httptest.NewRequest("POST", "/", strings.NewReader("{")), &v); err == nil {
		t.Fatal("malformed body accepted")
	}
}

func TestManifestAgents(t *testing.T) {
	m := valid()
	m.Agents = AgentIDs{Providers: []string{"acme"}, Harnesses: []string{"acme-cli"}, ModelPrefixes: []string{"acme/", "gpt-"}}
	m.Harnesses = []Harness{{ID: "acme-cli", Adapter: harness.Pane(harness.PaneSpec{Name: "acme-cli"})}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	m.Agents = AgentIDs{Harnesses: []string{"claude"}, ModelPrefixes: []string{"claude-"}}
	m.Harnesses = []Harness{{ID: "claude", Adapter: harness.Pane(harness.PaneSpec{Name: "claude"})}}
	if err := m.Validate(); err != nil {
		t.Fatalf("a harness named after the native provider: %v", err)
	}
	for name, a := range map[string]AgentIDs{
		"upper-case harness":  {Harnesses: []string{"Acme"}},
		"undescribed harness": {Harnesses: []string{"acme-cli"}},
		"declared twice":      {Providers: []string{"acme", "acme"}},
		"native provider":     {Providers: []string{NativeProvider}},
		"native alias":        {Providers: []string{"native"}},
		"provider over 63":    {Providers: []string{strings.Repeat("a", 64)}},
		"empty prefix":        {ModelPrefixes: []string{""}},
		"prefix with a space": {ModelPrefixes: []string{"a b"}},
		"overlapping":         {ModelPrefixes: []string{"acme/", "acme/x/"}},
	} {
		m := valid()
		m.Agents = a
		if err := m.Validate(); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestAgentIDsNamesAndOverlaps(t *testing.T) {
	a := AgentIDs{Providers: []string{"acme"}, Harnesses: []string{"acme-cli"}, ModelPrefixes: []string{"acme/"}}
	for sel, want := range map[AgentSelection]bool{
		{}:                                  false,
		{Provider: NativeProvider}:          false,
		{Model: "other-large"}:              false,
		{Provider: "acme"}:                  true,
		{Harness: "acme-cli"}:               true,
		{Model: "acme/big"}:                 true,
		{Model: "x/acme/big"}:               false,
		{Harness: "other", Model: "acme/s"}: true,
	} {
		if got := a.Names(sel); got != want {
			t.Errorf("Names(%+v) = %v, want %v", sel, got, want)
		}
	}
	if got := a.Overlaps(AgentIDs{ModelPrefixes: []string{"acme/x"}}); got != "model prefix acme/" {
		t.Errorf("Overlaps = %q", got)
	}
	if got := a.Overlaps(AgentIDs{Harnesses: []string{"other"}}); got != "" {
		t.Errorf("Overlaps = %q, want none", got)
	}
}
