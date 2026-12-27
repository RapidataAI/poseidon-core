package spawn

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const owner = "spawn-owner@example.com"

// The test people's users.id, seeded by openDB under their emails.
const (
	ownerID   = "00000000-0000-4000-a000-0000000000a1"
	watcherID = "00000000-0000-4000-a000-0000000000a2"
	otherID   = "00000000-0000-4000-a000-0000000000a3"
)

var idOf = map[string]string{owner: ownerID, "spawn-watcher@example.com": watcherID, "other@example.com": otherID}

func written(t *testing.T, err error) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	moduleapi.WriteSpawnError(rec, err)
	return rec
}

// Every refusal is a *SpawnError carrying the answer core gave before the Spawner.
func TestPrepareRefusals(t *testing.T) {
	ctx := context.Background()
	creds := registered(t)
	cases := []struct {
		name   string
		creds  *fakeCreds
		req    moduleapi.SpawnRequest
		want   string
		code   int
		paused bool
	}{
		{"no credential store", nil, moduleapi.SpawnRequest{OwnerID: ownerID},
			`{"error":"missing_credentials","message":"` + vessel.NoUserCredsMessage + `"}`, http.StatusPreconditionRequired, false},
		{"no owner", &creds, moduleapi.SpawnRequest{OwnerID: "  "},
			`{"error":"missing_credentials","message":"` + vessel.NoUserCredsMessage + `"}`, http.StatusPreconditionRequired, false},
		{"no pane token", &fakeCreds{Store: ownerStore(t)}, moduleapi.SpawnRequest{OwnerID: ownerID},
			`{"error":"missing_credentials","message":"` + vessel.NoUserCredsMessage + `"}`, http.StatusPreconditionRequired, false},
		{"credential lookup fails", &fakeCreds{Store: creds.Store, secretErr: errors.New("k8s down")}, moduleapi.SpawnRequest{OwnerID: ownerID},
			`{"error":"internal","message":"failed to check pane credential"}`, http.StatusInternalServerError, false},
		{"pane on provider relay", &creds, moduleapi.SpawnRequest{OwnerID: ownerID, Provider: agentstest.RelayProvider},
			`{"error":"invalid_request","message":"harness pane cannot pair with provider \"relay\""}`,
			http.StatusBadRequest, false},
		{"tainted chat under a parent", &creds, moduleapi.SpawnRequest{OwnerID: ownerID,
			Chat: &moduleapi.SpawnChat{Taint: "scan", ParentVessel: "ves-parent"}},
			`{"error":"invalid_request","message":"a tainted chat is top-level"}`, http.StatusBadRequest, false},
		{"maintenance", &creds, moduleapi.SpawnRequest{OwnerID: ownerID},
			`{"error":"maintenance","message":"poseidon is in maintenance"}`, http.StatusServiceUnavailable, true},
	}
	for _, tc := range cases {
		s := paneService(t, tc.creds)
		if tc.paused {
			s.Paused = func(context.Context, string) error { return moduleapi.ErrMaintenance }
		}
		_, err := s.Prepare(ctx, tc.req)
		if _, ok := errors.AsType[*moduleapi.SpawnError](err); !ok {
			t.Errorf("%s: Prepare = %v, want a *SpawnError", tc.name, err)
			continue
		}
		rec := written(t, err)
		if rec.Code != tc.code || strings.TrimSpace(rec.Body.String()) != tc.want {
			t.Errorf("%s: wrote %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.code, tc.want)
		}
		if tc.code == http.StatusPreconditionRequired && strings.Contains(tc.want, "missing_credentials") &&
			(!errors.Is(err, moduleapi.ErrNoCredentials) || !errors.Is(err, vessel.ErrNoUserCredentials)) {
			t.Errorf("%s: %v does not match ErrNoCredentials", tc.name, err)
		}
	}

	p, err := paneService(t, &creds).Prepare(ctx, moduleapi.SpawnRequest{OwnerID: ownerID})
	if err != nil || !ids.IsVessel(p.VesselName()) {
		t.Fatalf("Prepare = %v, %v; want a fresh vessel name", p, err)
	}
	if rec := httptest.NewRecorder(); moduleapi.WriteSpawnError(rec, errors.New("anything else")) || rec.Body.Len() != 0 {
		t.Errorf("a plain error is the caller's to answer; WriteSpawnError wrote %d %s", rec.Code, rec.Body)
	}
	from := paneService(t, &creds)
	from.Vessel = parentVessel
	for _, tc := range []struct {
		from *moduleapi.SpawnFrom
		code string
	}{{&moduleapi.SpawnFrom{Vessel: "session-gone"}, "not_found"}, {&moduleapi.SpawnFrom{}, "invalid_request"}} {
		if _, err := from.Prepare(ctx, moduleapi.SpawnRequest{From: tc.from}); !hasCode(err, tc.code) {
			t.Errorf("Prepare(From %+v) = %v, want %s", tc.from, err, tc.code)
		}
	}
	if _, err := from.Prepare(ctx, moduleapi.SpawnRequest{Harness: agentstest.RelayHarness, Model: agentstest.Model,
		From: &moduleapi.SpawnFrom{Vessel: "session-spawn-parent"}}); !hasCode(err, "bad_subtask") {
		t.Errorf("Prepare(a pane model on the relay harness) = %v, want bad_subtask", err)
	}
	if p, err := from.Prepare(ctx, moduleapi.SpawnRequest{Provider: agentstest.RelayProvider, From: &moduleapi.SpawnFrom{Vessel: "session-spawn-parent"}}); err != nil ||
		p.(*plan).req.Harness != agentstest.RelayHarness {
		t.Errorf("Prepare(a child picked onto provider relay alone) = %+v, %v; want it to resolve to the relay harness", p, err)
	}
	profiledParent := func(_ context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
		v, _ := parentVessel(ctx, "session-spawn-parent")
		v.Name, v.Spec.Profile = name, "triage"
		return v, nil
	}
	pf := paneService(t, &creds)
	pf.Vessel = profiledParent
	pf.Profile = func(name string) (moduleapi.Profile, bool) {
		return moduleapi.Profile{Name: name}, name == "triage"
	}
	if p, err := pf.Prepare(ctx, moduleapi.SpawnRequest{From: &moduleapi.SpawnFrom{Vessel: "ves-prof"}}); err != nil {
		t.Errorf("Prepare(child of profiled parent): %v", err)
	} else if pl, ok := p.(*plan); !ok || pl.req.Profile != "triage" {
		t.Errorf("child of profiled parent lost confinement: %+v", p)
	}
	if _, err := pf.Prepare(ctx, moduleapi.SpawnRequest{
		From:    &moduleapi.SpawnFrom{Vessel: "ves-prof"},
		Profile: "other-profile",
	}); !hasCode(err, "forbidden") {
		t.Errorf("Prepare(profile change on profiled parent) = %v, want forbidden", err)
	}
	if _, err := pf.Prepare(ctx, moduleapi.SpawnRequest{
		From:  &moduleapi.SpawnFrom{Vessel: "ves-prof"},
		Repos: []moduleapi.SpawnRepo{{URL: "org/repo"}},
	}); !hasCode(err, "invalid_request") {
		t.Errorf("Prepare(repos on profiled parent child) = %v, want invalid_request", err)
	}
	machines := paneService(t, &creds)
	machines.Machines = highmem(t)
	if _, err := machines.Prepare(ctx,
		moduleapi.SpawnRequest{OwnerID: ownerID, Machine: "gpu-l4"}); !hasCode(err, "invalid_request") {
		t.Errorf("Prepare(a machine this deployment lacks) = %v, want invalid_request", err)
	}
	for _, req := range []moduleapi.SpawnRequest{{Provider: "gemini"}, {Harness: "Aider!"}, {Effort: "huge"}, {AgentMode: "yolo"}} {
		req.OwnerID = ownerID
		_, err := paneService(t, &creds).Prepare(ctx, req)
		if se, ok := errors.AsType[*moduleapi.SpawnError](err); !ok || se.Status != http.StatusBadRequest || se.Code != "invalid_request" {
			t.Errorf("Prepare(%+v) = %v, want a 400 invalid_request", req, err)
		}
	}
}

// parentVessel serves session-spawn-parent, owned by the test owner on pane-small at low effort.
func parentVessel(_ context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
	if name != "session-spawn-parent" {
		return nil, nil
	}
	v := &poseidonv1alpha1.Vessel{}
	v.Name = name
	v.Spec.OwnerID, v.Spec.OwnerEmail, v.Spec.OwnerName = ownerID, owner, "Spawn Owner"
	v.Spec.Harness = agentstest.Harness
	v.Spec.Model, v.Spec.Effort = "pane-small", poseidonv1alpha1.VesselEffort("low")
	return v, nil
}

func hasCode(err error, code string) bool {
	se, ok := errors.AsType[*moduleapi.SpawnError](err)
	return ok && se.Code == code
}

func openDB(t *testing.T) *db.DB {
	t.Helper()
	d := dbtest.OpenDB(t)
	if _, err := d.Pool.Exec(context.Background(), `CREATE TABLE IF NOT EXISTS hook_probe (item_id uuid PRIMARY KEY, title text, brief text)`); err != nil {
		t.Fatal(err)
	}
	for email, id := range idOf {
		if _, err := d.Pool.Exec(context.Background(), `INSERT INTO users (id, email, display_name) VALUES ($1, $2, 'Spawn Owner')
			ON CONFLICT DO NOTHING`, id, email); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func service(t *testing.T, d *db.DB, creds fakeCreds) *Service {
	t.Helper()
	items := productitems.New(d)
	items.WorkHooks().Add("board", placeProbe)
	s := New(d, nil, chatstore.New(d), items)
	s.creds = creds
	s.DefaultHarness = agentstest.Harness
	s.Agents = paneAgents(t, agents.Serving, agents.Serving, creds.Store)
	return s
}

// placeProbe stands in for a module's work hook: it records the card it placed.
func placeProbe(ctx context.Context, tx pgx.Tx, ev moduleapi.WorkEvent) error {
	_, err := tx.Exec(ctx, `INSERT INTO hook_probe (item_id, title, brief) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, ev.CardID, ev.Title, ev.Brief)
	return err
}

// record is what a spawn wrote for one vessel, ids replaced by their roles.
type record struct {
	Spec                        map[string]any
	Spawns, Links, Items, Chats int
	VesselChat                  string
	Title, Brief, Status        string
	Owner                       string
	Placed                      bool
	ChatTitle, ChatParent, Seed string
	ChatStatus                  string
	ChatCompleted, OpenReady    bool
	ChatUnlisted                bool
	ChatTaint                   string
}

func snapshot(t *testing.T, d *db.DB, vesselName string) record {
	t.Helper()
	ctx := context.Background()
	var r record
	q := func(sql string, dest ...any) {
		t.Helper()
		if err := d.Pool.QueryRow(ctx, sql, vesselName).Scan(dest...); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	q(`SELECT count(*) FROM vessels WHERE name = $1 AND spawn_spec IS NOT NULL`, &r.Spawns)
	q(`SELECT count(*) FROM vessels WHERE name = $1`, &r.Links)
	q(`SELECT count(*) FROM vessels WHERE name = $1 AND card_id IS NOT NULL`, &r.Items)
	q(`SELECT count(*) FROM chats WHERE source = 'dashboard' AND external_key = $1`, &r.Chats)
	var spec []byte
	var vesselChat, chatID *string
	q(`SELECT spawn_spec FROM vessels WHERE name = $1`, &spec)
	q(`SELECT id FROM chats WHERE vessel = $1`, &vesselChat)
	if spec != nil {
		if err := json.Unmarshal(spec, &r.Spec); err != nil {
			t.Fatal(err)
		}
	}
	q(`SELECT coalesce(p.title, ''), coalesce(p.brief, ''), coalesce(v.work_state, ''), u.email, p.item_id IS NOT NULL
		FROM vessels v JOIN users u ON u.id = v.owner_id LEFT JOIN hook_probe p ON p.item_id = v.card_id
		WHERE v.name = $1 AND v.card_id IS NOT NULL`,
		&r.Title, &r.Brief, &r.Status, &r.Owner, &r.Placed)
	var parent *string
	var completed *string
	q(`SELECT c.id, coalesce(c.title, ''), c.parent_chat_id, c.status, c.completed_at::text, c.prs_open_ready, c.unlisted, coalesce(c.taint, ''),
		coalesce((SELECT m.content->>'text' FROM messages m WHERE m.chat_id = c.id ORDER BY m.seq LIMIT 1), '')
		FROM chats c WHERE c.source = 'dashboard' AND c.external_key = $1`,
		&chatID, &r.ChatTitle, &parent, &r.ChatStatus, &completed, &r.OpenReady, &r.ChatUnlisted, &r.ChatTaint, &r.Seed)
	r.ChatCompleted = completed != nil
	role := func(u *string) string {
		switch {
		case u == nil:
			return ""
		case chatID != nil && *u == *chatID:
			return "chat"
		}
		return *u
	}
	r.VesselChat, r.ChatParent = role(vesselChat), role(parent)
	return r
}

// For each caller shape, one Spawn writes one spawn request with the decoded spec, one tracked
// vessel the work hook placed, and the chat when asked for one.
func TestSpawnWritesOneRecordPerCaller(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	chats := chatstore.New(d)
	authorID, err := chats.EnsureUser(ctx, owner, "Spawn Owner")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := chats.EnsureChatBySourceKey(ctx, authorID, chatstore.SourceDashboard, "session-spawn-parent", "RFC")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, `UPDATE chats SET prs_open_ready = true WHERE id = $1`, parent); err != nil {
		t.Fatal(err)
	}

	const brief, trimmed = "  Build the thing.\n\nCarefully.\n", "Build the thing.\n\nCarefully."
	spec := func(extra map[string]any) map[string]any {
		m := map[string]any{"prompt": trimmed, "ownerID": ownerID, "ownerEmail": owner, "ownerName": "Spawn Owner", "harness": agentstest.Harness,
			"credentialRefs": []any{paneRef(owner)}}
		maps.Copy(m, extra)
		return m
	}
	item := record{Spawns: 1, Links: 1, Items: 1, Brief: trimmed, Status: "building",
		Owner: owner, Placed: true}
	withChat := func(r record, title, parentRole string) record {
		r.Chats, r.VesselChat = 1, "chat"
		r.ChatTitle, r.ChatParent, r.Seed, r.ChatStatus = title, parentRole, trimmed, chatstore.StatusActive
		r.OpenReady = parentRole != ""
		return r
	}
	featureRequest := item
	featureRequest.Spec, featureRequest.Title = spec(nil), "FR-1: Thing"
	rfc := withChat(item, "RFC", parent)
	rfc.Title, rfc.Spec = "RFC", spec(map[string]any{"model": "openrouter/x/y", "provider": moduleapi.NativeProvider,
		"effort": "high", "credentialRefs": []any{paneRef(owner), map[string]any{"secretRef": "or-secret",
			"envMapping": map[string]any{"OPENROUTER_API_KEY": "key"}}}})
	experiment := withChat(item, trimmed, "")
	experiment.Title, experiment.Spec = trimmed, spec(map[string]any{"agentMode": "plan", "repos": []any{
		map[string]any{"url": "example-org/a", "branch": "b"}, map[string]any{"url": "example-org/c"}}})
	child := withChat(item, "child goal", parent)
	child.Title, child.Spec = "child goal", spec(map[string]any{"model": "pane-small",
		"effort": "low", "machine": "highmem", "labels": map[string]any{"poseidon.codes/source": "spawn"}})
	cases := []struct {
		name string
		req  moduleapi.SpawnRequest
		want record
	}{
		{"split child", moduleapi.SpawnRequest{Title: "child goal", Prompt: brief, Source: "spawn", Machine: "highmem",
			Tracked: &moduleapi.SpawnTracked{},
			Chat:    &moduleapi.SpawnChat{ParentVessel: "session-spawn-parent"}, From: &moduleapi.SpawnFrom{Vessel: "session-spawn-parent"}},
			child},
		{"feature request", moduleapi.SpawnRequest{Title: "FR-1: Thing", Prompt: brief, Tracked: &moduleapi.SpawnTracked{}},
			featureRequest},
		{"rfc", moduleapi.SpawnRequest{Title: "RFC", Prompt: brief, Model: "openrouter/x/y", Provider: "native",
			Harness: agentstest.Harness, Effort: "high", Tracked: &moduleapi.SpawnTracked{}, Chat: &moduleapi.SpawnChat{ParentChatID: parent}},
			rfc},
		{"experiment", moduleapi.SpawnRequest{Prompt: brief, AgentMode: "plan", Tracked: &moduleapi.SpawnTracked{},
			Chat: &moduleapi.SpawnChat{}, Repos: []moduleapi.SpawnRepo{{URL: "example-org/a", Branch: "b"}, {URL: "example-org/c"}}},
			experiment},
	}
	s := service(t, d, fakeCreds{Store: ownerStore(t, owner), sharedKey: true})
	s.Vessel = parentVessel
	s.Machines = highmem(t)
	for _, tc := range cases {
		tc.req.OwnerID, tc.req.OwnerName = " "+ownerID, "Spawn Owner "
		got, err := s.Spawn(ctx, tc.req, nil)
		if err != nil {
			t.Fatalf("%s: Spawn = %v", tc.name, err)
		}
		if have := snapshot(t, d, got.VesselName); !reflect.DeepEqual(have, tc.want) {
			t.Errorf("%s:\n wrote %+v\n want  %+v", tc.name, have, tc.want)
		}
		if got.CardID == "" || (got.ChatID == "") == (tc.req.Chat != nil) {
			t.Errorf("%s: Spawned = %+v", tc.name, got)
		}
	}
}

// An error from within, or a failing write, leaves nothing behind; a refused spawn
// writes nothing at all.
func TestSpawnIsAllOrNothing(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	s := service(t, d, registered(t))
	counts := func() [4]int {
		var c [4]int
		for i, table := range []string{"vessels", "chats", "messages", "users"} {
			if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&c[i]); err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	before := counts()
	boom := errors.New("boom")
	var seen moduleapi.Spawned
	_, err := s.Spawn(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Prompt: "x", Tracked: &moduleapi.SpawnTracked{},
		Chat: &moduleapi.SpawnChat{}}, func(_ context.Context, tx pgx.Tx, sp moduleapi.Spawned) error {
		seen = sp
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM vessels WHERE name = $1 AND spawn_spec IS NOT NULL`, sp.VesselName).Scan(&n); err != nil || n != 1 {
			t.Errorf("within sees %d spawn requests, %v; want the uncommitted one", n, err)
		}
		return boom
	})
	if !errors.Is(err, boom) || seen.CardID == "" || seen.ChatID == "" {
		t.Fatalf("Spawn = %v (within saw %+v); want within's error after item and chat", err, seen)
	}
	if after := counts(); after != before {
		t.Fatalf("rows %v -> %v: a failed within left a trace", before, after)
	}

	refused := service(t, d, fakeCreds{Store: ownerStore(t)})
	if _, err := refused.Spawn(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Prompt: "x", Tracked: &moduleapi.SpawnTracked{}},
		func(context.Context, pgx.Tx, moduleapi.Spawned) error {
			t.Error("within ran for a spawn refused for credentials")
			return nil
		}); !errors.Is(err, moduleapi.ErrNoCredentials) {
		t.Fatalf("Spawn without credentials = %v", err)
	}
	if after := counts(); after != before {
		t.Fatalf("rows %v -> %v: a refused spawn wrote", before, after)
	}
}

// A chat that fails to open is rolled back on its own and the spawn commits without
// it, unless the chat is required; a chat asked to open archived or completed does.
func TestSpawnChatDegradesAndCloses(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	s := service(t, d, registered(t))
	got, err := s.Spawn(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Prompt: "orphan", Tracked: &moduleapi.SpawnTracked{},
		Chat: &moduleapi.SpawnChat{ParentChatID: "7f1c0c39-0000-4000-8000-000000000000"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := snapshot(t, d, got.VesselName); got.ChatID != "" || r.Chats != 0 || r.Spawns != 1 || r.Items != 1 ||
		r.VesselChat != "" {
		t.Fatalf("Spawned %+v wrote %+v; want the spawn without its chat", got, r)
	}
	p, err := s.Prepare(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Prompt: "watch", Tracked: &moduleapi.SpawnTracked{},
		Chat: &moduleapi.SpawnChat{ParentChatID: "7f1c0c39-0000-4000-8000-000000000000", Required: true}})
	if err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error { _, err := p.Enqueue(ctx, tx); return err })
	if r := snapshot(t, d, p.VesselName()); err == nil || !strings.Contains(err.Error(), "open the vessel's chat") ||
		r.Chats != 0 || r.Spawns != 0 || r.Items != 0 {
		t.Fatalf("a required chat that failed: %v, wrote %+v; want the spawn refused with nothing written", err, r)
	}

	const watcher = "spawn-watcher@example.com"
	s = service(t, d, fakeCreds{Store: ownerStore(t, watcher)})
	for _, c := range []moduleapi.SpawnChat{
		{Archived: true, Seed: "the routine's own prompt"}, {Completed: true, Required: true}, {Unlisted: true, Required: true},
		{Taint: "background"},
	} {
		got, err := s.Spawn(ctx, moduleapi.SpawnRequest{OwnerID: watcherID, OwnerName: "Triage Owner", Prompt: "watch",
			Title: "Triage", Chat: &c, Source: "scheduler"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		r := snapshot(t, d, got.VesselName)
		wantStatus, wantSeed := chatstore.StatusActive, "watch"
		if c.Archived {
			wantStatus, wantSeed = chatstore.StatusArchived, c.Seed
		}
		if r.Items != 0 || r.Links != 1 || r.Spawns != 1 || r.VesselChat != "chat" ||
			r.ChatTitle != "Triage" || r.ChatStatus != wantStatus || r.ChatCompleted != c.Completed ||
			r.ChatUnlisted != c.Unlisted || r.ChatTaint != c.Taint || r.Seed != wantSeed {
			t.Errorf("chat %+v wrote %+v", c, r)
		}
		labels, _ := r.Spec["labels"].(map[string]any)
		if labels[SourceLabel] != "scheduler" {
			t.Errorf("spec labels = %v", r.Spec["labels"])
		}
		var named int
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM chats WHERE vessel = $1`, got.VesselName).Scan(&named); err != nil || named != 1 {
			t.Errorf("chat %+v: %d chats name the vessel (%v), want its one", c, named, err)
		}
		var author string
		if err := d.Pool.QueryRow(ctx, `SELECT u.display_name FROM chats c JOIN users u ON u.id = c.author_id
			WHERE c.vessel = $1`, got.VesselName).Scan(&author); err != nil || author != "Triage Owner" {
			t.Errorf("chat %+v: author named %q (%v), want the request's owner name", c, author, err)
		}
	}
}

// A plan enqueued into the caller's transaction exists only once that commits.
func TestPlanEnqueuesIntoTheCallersTransaction(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	p, err := service(t, d, registered(t)).Prepare(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Prompt: "routine"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Enqueue(ctx, tx)
	if err != nil || got.VesselName != p.VesselName() || got.CardID != "" || got.ChatID != "" {
		t.Fatalf("Enqueue = %+v, %v", got, err)
	}
	if r := snapshot(t, d, p.VesselName()); r.Spawns != 0 {
		t.Fatal("an uncommitted plan is visible")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := snapshot(t, d, p.VesselName())
	want := map[string]any{"prompt": "routine", "ownerID": ownerID, "ownerEmail": owner, "ownerName": "Spawn Owner", "harness": agentstest.Harness, "credentialRefs": []any{paneRef(owner)}}
	if r.Spawns != 1 || !reflect.DeepEqual(r.Spec, want) {
		t.Fatalf("committed plan wrote %+v, spec want %v", r, want)
	}
}

// A chat spawned with History opens on that chat's messages and tool calls, then the note.
func TestSpawnChatStartsWithHistory(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	chats := chatstore.New(d)
	authorID, err := chats.EnsureUser(ctx, owner, "Owner")
	if err != nil {
		t.Fatal(err)
	}
	from, err := chats.EnsureChatBySourceKey(ctx, authorID, chatstore.SourceDashboard, "session-history-src", "Old")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct{ role, text, uuid string }{{"user", "the codeword is tidepool", "u-1"}, {"assistant", "noted", "a-1"}} {
		if _, err := chats.Append(ctx, from, chatstore.AppendInput{Role: m.role, Text: m.text, TranscriptUUID: m.uuid}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Pool.Exec(ctx, `INSERT INTO chat_tool_events (chat_id, tool, verb) VALUES ($1, 'Bash', 'ran')`, from); err != nil {
		t.Fatal(err)
	}
	got, err := service(t, d, registered(t)).Spawn(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Chat: &moduleapi.SpawnChat{
		Required: true,
		History: &moduleapi.SpawnHistory{FromChatID: from, Note: "Restored from Old",
			Action: moduleapi.ChatAction{Kind: "transcripts.restored", URL: "/chat/" + from, Label: "Old"}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := d.Pool.Query(ctx, `SELECT role, content->>'text', COALESCE(transcript_uuid, ''), COALESCE(content->'action'->>'kind', '')
		FROM messages WHERE chat_id = $1 ORDER BY seq`, got.ChatID)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for rows.Next() {
		var role, text, uuid, kind string
		if err := rows.Scan(&role, &text, &uuid, &kind); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, strings.Join([]string{role, text, uuid, kind}, "|"))
	}
	want := []string{"user|the codeword is tidepool|u-1|", "assistant|noted|a-1|", "system|Restored from Old||transcripts.restored"}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("messages = %q, want %q", seen, want)
	}
	var tools int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM chat_tool_events WHERE chat_id = $1`, got.ChatID).Scan(&tools); err != nil || tools != 1 {
		t.Fatalf("tool events = %d (%v), want the source's one", tools, err)
	}
}

func highmem(t *testing.T) machineprofile.Set {
	t.Helper()
	set, err := machineprofile.Parse(`[{"name":"highmem"}]`)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// Resume recreates only its owner's gone vessel, under its name, on the agent the request names or else
// its last spawn ran, with no prompt and every dashboard chat's reply routing back.
func TestResume(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	chats := chatstore.New(d)
	authorID, err := chats.EnsureUser(ctx, owner, "Spawn Owner")
	if err != nil {
		t.Fatal(err)
	}
	gone := func(name, spec string, keys map[string]string) {
		t.Helper()
		if _, err := d.Pool.Exec(ctx, `INSERT INTO vessels (name, owner_id, gone_at, spawn_spec, spawn_applied_at)
			VALUES ($1, $2, now(), $3::jsonb, now()) ON CONFLICT (name) DO UPDATE SET gone_at = now(),
			spawn_spec = EXCLUDED.spawn_spec, spawn_applied_at = now()`, name, authorID, spec); err != nil {
			t.Fatal(err)
		}
		for key, source := range keys {
			if _, err := chats.EnsureChatOnVessel(ctx, authorID, source, key, name, "t"); err != nil {
				t.Fatal(err)
			}
		}
	}
	gone("ves-resume-dash", `{"prompt":"first task","harness":"pane","model":"pane-small","effort":"low","machine":"retired"}`,
		map[string]string{"ves-resume-dash": chatstore.SourceDashboard, "cht_resumekeyed": chatstore.SourceDashboard})
	gone("ves-resume-external", `null`, map[string]string{"space|thread": "chat_app"})
	gone("ves-resume-live", `null`, nil)
	gone("ves-resume-bare", `null`, map[string]string{"ves-resume-bare": chatstore.SourceDashboard})

	want := map[string]any{"ownerID": ownerID, "ownerEmail": owner, "ownerName": "Spawn Owner", "model": "pane-small", "effort": "low",
		"harness": agentstest.Harness, "credentialRefs": []any{paneRef(owner)},
		"annotations": map[string]any{vessel.ChatSessionAnnotationPrefix + "cht_resumekeyed": "dashboard|cht_resumekeyed"}}
	recorded := maps.Clone(want)
	recorded["model"], recorded["effort"] = agentstest.Model, "max"
	cases := []struct {
		name, vessel, owner, code string
		agent                     moduleapi.SpawnRequest
		want                      map[string]any
	}{
		{"owner resumes", "ves-resume-dash", owner, "", moduleapi.SpawnRequest{}, want},
		{"on the agent it recorded", "ves-resume-dash", owner, "",
			moduleapi.SpawnRequest{Harness: agentstest.Harness, Model: agentstest.Model, Effort: "max"}, recorded},
		{"a fallback harness yields to its spawn request", "ves-resume-dash", owner, "", moduleapi.SpawnRequest{ResumeHarness: agentstest.RelayHarness}, want},
		{"a fallback harness runs where no spawn request named one", "ves-resume-bare", owner, "", moduleapi.SpawnRequest{ResumeHarness: agentstest.RelayHarness},
			map[string]any{"ownerID": ownerID, "ownerEmail": owner, "ownerName": "Spawn Owner", "harness": agentstest.RelayHarness, "provider": agentstest.RelayProvider,
				"credentialRefs": want["credentialRefs"]}},
		{"a recorded default model stays default", "ves-resume-dash", owner, "", moduleapi.SpawnRequest{Harness: agentstest.Harness, Effort: "high"},
			map[string]any{"ownerID": ownerID, "ownerEmail": owner, "ownerName": "Spawn Owner", "effort": "high", "harness": agentstest.Harness,
				"credentialRefs": want["credentialRefs"], "annotations": want["annotations"]}},
		{"someone else", "ves-resume-dash", "other@example.com", moduleapi.CodeNotResumable, moduleapi.SpawnRequest{}, nil},
		{"never gone", "ves-resume-unknown", owner, moduleapi.CodeNotResumable, moduleapi.SpawnRequest{}, nil},
		{"external chat thread", "ves-resume-external", owner, moduleapi.CodeNotResumable, moduleapi.SpawnRequest{}, nil},
		{"CR still there", "ves-resume-live", owner, moduleapi.CodeNotResumable, moduleapi.SpawnRequest{}, nil},
	}
	s := service(t, d, fakeCreds{Store: ownerStore(t, owner, "other@example.com")})
	s.Vessel = func(_ context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
		if name == "ves-resume-live" {
			return &poseidonv1alpha1.Vessel{}, nil
		}
		return nil, nil
	}
	for _, tc := range cases {
		req := tc.agent
		req.OwnerID, req.OwnerName, req.Resume = idOf[tc.owner], "Spawn Owner", tc.vessel
		if tc.code == "" && tc.vessel != "ves-resume-bare" {
			gone(tc.vessel, `{"prompt":"first task","harness":"pane","model":"pane-small","effort":"low","machine":"retired"}`, nil)
		}
		got, err := s.Spawn(ctx, req, nil)
		if tc.code != "" {
			if !hasCode(err, tc.code) {
				t.Errorf("%s: err = %v, want %s", tc.name, err, tc.code)
			}
			continue
		}
		if err != nil || got.VesselName != tc.vessel || got.ChatID != "" || got.CardID != "" {
			t.Fatalf("%s: Spawn = %+v, %v", tc.name, got, err)
		}
		if have := snapshot(t, d, tc.vessel).Spec; !reflect.DeepEqual(have, tc.want) {
			t.Errorf("%s:\n spec %+v\n want %+v", tc.name, have, tc.want)
		}
	}
}

func TestSpawnInheritsSharedEver(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()
	s := service(t, d, registered(t))
	privParent, err := s.Spawn(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Prompt: "priv"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sharedParent, err := s.Spawn(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Prompt: "shared"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, `UPDATE vessels SET shared_ever = true WHERE name = $1`, sharedParent.VesselName); err != nil {
		t.Fatal(err)
	}
	s.Vessel = func(_ context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
		v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{
			OwnerID: ownerID, OwnerEmail: owner, OwnerName: "Spawn Owner", Harness: agentstest.Harness,
		}}
		v.Name = name
		return v, nil
	}
	for _, tc := range []struct {
		name, parent string
		want         bool
	}{
		{"private parent", privParent.VesselName, false},
		{"shared parent", sharedParent.VesselName, true},
	} {
		child, err := s.Spawn(ctx, moduleapi.SpawnRequest{
			OwnerID: ownerID, Prompt: "child", From: &moduleapi.SpawnFrom{Vessel: tc.parent},
		}, nil)
		if err != nil {
			t.Fatalf("%s: Spawn: %v", tc.name, err)
		}
		var got bool
		if err := d.Pool.QueryRow(ctx, `SELECT shared_ever FROM vessels WHERE name = $1`, child.VesselName).Scan(&got); err != nil || got != tc.want {
			t.Fatalf("%s: shared_ever = %v (%v), want %v", tc.name, got, err, tc.want)
		}
	}
}
