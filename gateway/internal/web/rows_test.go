package web

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/authztest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestSessionResponseSplicesOverlayKeys(t *testing.T) {
	resp := sessionResponse{Name: "session-a", Phase: "Running", Mode: "cli", CreatedAt: "t"}
	plain, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"name":"session-a","phase":"Running","ready":false,"mode":"cli","createdAt":"t"}`; string(plain) != want {
		t.Fatalf("no overlay keys: %s, want %s", plain, want)
	}
	if err := resp.setExtra("tags", []string{"a<b"}); err != nil {
		t.Fatal(err)
	}
	_ = resp.setExtra("priority", 3)
	_ = resp.setExtra("gone", "x")
	_ = resp.setExtra("gone", nil)
	got, err := json.Marshal([]sessionResponse{resp})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"session-a","phase":"Running","ready":false,"mode":"cli","createdAt":"t","priority":3,"tags":["a\u003cb"]}]`
	if string(got) != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	if resp := (sessionResponse{}); resp.setExtra("x", 1) != nil {
		t.Fatal("setExtra on a fresh response")
	}
}

// No overlay may take a key a sessionResponse field already writes.
func TestSessionPointsRefuseCoreKeys(t *testing.T) {
	h := newTestHandler(t)
	for _, key := range []string{"name", "workState", "hasChat", "itemId", "tags"} {
		err := h.SessionPoints().Register("intruder", extpoints.Contribution{Overlays: []moduleapi.SessionOverlay{{
			Keys: []string{key}, Read: func(context.Context, moduleapi.Viewer, []moduleapi.OverlayRow) ([]map[string]any, error) {
				return nil, nil
			},
		}}})
		if err == nil {
			t.Errorf("overlay key %q was accepted", key)
		}
	}
	for _, verb := range []string{"reassign", "workstate", "prompt"} {
		if err := h.SessionPoints().Declare("intruder", []string{verb}); err == nil {
			t.Errorf("core verb %q was accepted as a session action", verb)
		}
	}
}

func listSessions(t *testing.T, h *Handler) []map[string]any {
	t.Helper()
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rr.Code, rr.Body)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Items
}

// The core feed carries the board's tags without a priority.
func TestCoreFeedCarriesTags(t *testing.T) {
	h := newTestHandler(t, taggedVessel("session-tagged", "infra", "ui"))
	items := listSessions(t, h)
	if len(items) != 1 || !reflect.DeepEqual(items[0]["tags"], []any{"infra", "ui"}) {
		t.Fatalf("items = %v, want the tags from the annotation", items)
	}
	if _, ok := items[0]["priority"]; ok {
		t.Fatal("the core feed grew a priority")
	}
}

// A failing or panicking overlay, or one of a module the viewer may not open, leaves only its own keys absent;
// the others still apply.
func TestFailingOverlayLeavesOnlyItsKeys(t *testing.T) {
	h := newTestHandler(t, taggedVessel("session-tagged", "infra"))
	read := func(err error, panics bool) func(context.Context, moduleapi.Viewer, []moduleapi.OverlayRow) ([]map[string]any, error) {
		return func(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			if panics {
				panic("overlay panicked")
			}
			out := make([]map[string]any, len(rows))
			for i := range rows {
				out[i] = map[string]any{"good": true, "undeclared": 1}
			}
			return out, err
		}
	}
	for module, ov := range map[string]moduleapi.SessionOverlay{
		"broken":  {Keys: []string{"broken"}, Read: read(errors.New("boom"), false)},
		"panicky": {Keys: []string{"panicky"}, Read: read(nil, true)},
		"good":    {Keys: []string{"good"}, Read: read(nil, false)},
		"short": {Keys: []string{"short"}, Read: func(context.Context, moduleapi.Viewer, []moduleapi.OverlayRow) ([]map[string]any, error) {
			return nil, nil
		}},
		"denied": {Keys: []string{"denied"}, Read: func(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			out := make([]map[string]any, len(rows))
			for i := range rows {
				out[i] = map[string]any{"denied": true}
			}
			return out, nil
		}},
	} {
		if err := h.SessionPoints().Register(module, extpoints.Contribution{Overlays: []moduleapi.SessionOverlay{ov}}); err != nil {
			t.Fatal(err)
		}
	}
	caps := &authz.Capabilities{}
	for module, min := range map[string]moduleapi.Role{"broken": moduleapi.RoleViewer, "panicky": moduleapi.RoleViewer,
		"good": moduleapi.RoleViewer, "short": moduleapi.RoleViewer, "board": moduleapi.RoleViewer, "denied": moduleapi.RoleAdmin} {
		rule := moduleapi.CapabilityRule{Capability: moduleapi.ViewPermissionOf(module), MinRole: min}
		if err := caps.Register(module, []moduleapi.CapabilityRule{rule}); err != nil {
			t.Fatal(err)
		}
	}
	member := authztest.New(knownPeople{"rows-member@example.com"}).Service()
	member.Capabilities = caps
	h.modulePolicy = checkedAs{member, testUserID("rows-member@example.com")}
	item := listSessions(t, h)[0]
	if item["good"] != true || !reflect.DeepEqual(item["tags"], []any{"infra"}) {
		t.Fatalf("working overlays must still apply: %v", item)
	}
	for _, k := range []string{"broken", "panicky", "short", "undeclared", "denied"} {
		if _, ok := item[k]; ok {
			t.Fatalf("key %q present: %v", k, item)
		}
	}
}

// checkedAs answers every check as the person with userID.
type checkedAs struct {
	policy authz.Service
	userID string
}

func (c checkedAs) Can(ctx context.Context, _ string, p moduleapi.Permission) bool {
	return c.policy.Can(ctx, c.userID, p)
}

// An overlay sees the caller as its Viewer, both as an argument and in its context.
func TestOverlaySeesTheViewer(t *testing.T) {
	h := newTestHandler(t, taggedVessel("session-v"))
	var got []moduleapi.Viewer
	if err := h.SessionPoints().Register("probe", extpoints.Contribution{Overlays: []moduleapi.SessionOverlay{{
		Keys: []string{"probe"},
		Read: func(ctx context.Context, v moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			fromCtx, _ := moduleapi.ViewerFromContext(ctx)
			got = append(got, v, fromCtx)
			return make([]map[string]any, len(rows)), nil
		},
	}}}); err != nil {
		t.Fatal(err)
	}
	listSessions(t, h)
	if len(got) != 2 || got[0] != got[1] || got[0].Surface != moduleapi.SurfaceDashboard {
		t.Fatalf("viewers = %+v", got)
	}
}

// A Pending overlay runs only where a card shows pending items, whichever module owns it.
func TestPendingOverlaysFollowTheirFlagAndModule(t *testing.T) {
	h := newTestHandler(t)
	mark := func(key string, pending bool) moduleapi.SessionOverlay {
		read := func(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			out := make([]map[string]any, len(rows))
			for i := range out {
				out[i] = map[string]any{key: true}
			}
			return out, nil
		}
		summary := func(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]moduleapi.SessionSummaryPatch, error) {
			out := make([]moduleapi.SessionSummaryPatch, len(rows))
			for i := range out {
				out[i].Fields = map[string]json.RawMessage{key: json.RawMessage("true")}
			}
			return out, nil
		}
		return moduleapi.SessionOverlay{Keys: []string{key}, Pending: pending, Read: read, ReadSummary: summary}
	}
	for module, ov := range map[string]moduleapi.SessionOverlay{
		"approvals": mark("waits", true), "labels": mark("always", false), "parked": mark("parkedWaits", true),
	} {
		if err := h.SessionPoints().Register(module, extpoints.Contribution{Overlays: []moduleapi.SessionOverlay{ov}}); err != nil {
			t.Fatal(err)
		}
	}
	h.SessionPoints().SetState(func(m string) string {
		if m == "parked" {
			return extpoints.CodeUnavailable
		}
		return ""
	})
	keys := func(pending bool) []string {
		r := &row{resp: sessionResponse{Name: "session-a"}}
		h.render(context.Background(), moduleapi.Viewer{}, []*row{r}, renderOpts{CardOptions: moduleapi.CardOptions{Pending: pending}})
		return slices.Sorted(maps.Keys(r.resp.extra))
	}
	if got := keys(false); !slices.Equal(got, []string{"always"}) {
		t.Errorf("without Pending: %v, want only the plain overlay", got)
	}
	if got := keys(true); !slices.Equal(got, []string{"always", "waits"}) {
		t.Errorf("with Pending: %v, want both overlays of running modules", got)
	}
}

// Once a module shows lineage, a live session's parentRef and featureRef are its, not the CR's.
func TestLineageSourceReplacesTheCRsLineage(t *testing.T) {
	child, root := taggedVessel("node-child"), taggedVessel("session-root")
	child.Spec.ParentRef, child.Spec.FeatureRef = "session-stale", "session-stale"
	root.Spec.ParentRef = "session-stale"
	for _, tc := range []struct {
		name       string
		lineage    bool
		wantParent map[string]any
	}{
		{"no source keeps the CR", false, map[string]any{"node-child": "session-stale", "session-root": "session-stale"}},
		{"a source decides", true, map[string]any{"node-child": "session-root", "session-root": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler(t, child, root)
			if tc.lineage {
				h.Work().ShowLineage(func(_ context.Context, names []string) (map[string]moduleapi.Lineage, error) {
					return map[string]moduleapi.Lineage{"node-child": {Parent: "session-root", Feature: "session-root"}}, nil
				})
			}
			got := map[string]any{}
			for _, it := range listSessions(t, h) {
				got[it["name"].(string)] = it["parentRef"]
			}
			if !reflect.DeepEqual(got, tc.wantParent) {
				t.Fatalf("parentRef = %v, want %v", got, tc.wantParent)
			}
		})
	}
}

func TestGateChatCachesRecordForHandlers(t *testing.T) {
	rec := chatstore.ChatRecord{ID: "chat-cached-1", AuthorEmail: "alice@example.com", Title: "Cached"}
	ctx := context.WithValue(context.Background(), chatRecordKey{}, cachedChat{routeID: "chat-cached-1", rec: rec})
	h := newTestHandler(t) // chatStore is nil; a DB fallback would fail/panic

	rr := httptest.NewRecorder()
	got, ok := h.sessions.loadChat(ctx, rr, "chat-cached-1", "log", "err", "not found")
	if !ok || got.ID != rec.ID || got.Title != rec.Title {
		t.Fatalf("loadChat = %+v, ok=%v; want cached record", got, ok)
	}
	if _, hit := chatFrom(ctx, "other-chat"); hit {
		t.Fatal("chatFrom matched wrong routeID")
	}
	if _, hit := chatFrom(ctx, "  chat-cached-1  "); !hit {
		t.Fatal("chatFrom did not trim routeID")
	}
	if !strings.EqualFold(got.AuthorEmail, rec.AuthorEmail) {
		t.Fatalf("unexpected author %q", got.AuthorEmail)
	}
}

func TestListSessionsDBErrorFailsClosed(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://127.0.0.1:1/nope")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	pool.Close()

	h := newTestHandler(t, taggedVessel("session-a", "infra"))
	h.items = productitems.New(&db.DB{Pool: pool})

	rr := httptest.NewRecorder()
	h.HandleSessions(rr, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body=%s)", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "session list requires the database") {
		t.Fatalf("body = %q, want distinct non-summary 503 message", rr.Body.String())
	}
}

func TestCompactSummaryAllowlistAndOverlays(t *testing.T) {
	summaryAllowedKeys := map[string]bool{
		"name": true, "itemId": true, "phase": true, "ready": true, "url": true,
		"summary": true, "prompt": true, "mode": true, "model": true, "effort": true,
		"provider": true, "harness": true, "agentMode": true, "lastActive": true,
		"createdAt": true, "ownerId": true, "ownerName": true, "ownerEmail": true, "workState": true,
		"draft": true, "chat": true, "chats": true, "prs": true, "parentRef": true, "featureRef": true,
		"sessionKey": true, "keepWarm": true, "keepWarmUntil": true, "hasChat": true,
		"needsYou": true, "blockDismissed": true,
	}
	summaryClearedKeys := map[string]bool{
		"startTime": true, "machine": true, "lastOOMKill": true, "failureReason": true, "packs": true, "logins": true, "credentialStale": true,
		"pendingQuestions": true, "exposedUrls": true,
		"idleTimeoutMinutes": true, "retainUntil": true, "storageSizeGi": true, "caps": true,
	}

	// Pin every JSON field of sessionResponse into either allowed or cleared.
	for _, key := range jsonKeys(reflect.TypeFor[sessionResponse]()) {
		if !summaryAllowedKeys[key] && !summaryClearedKeys[key] {
			t.Errorf("sessionResponse JSON key %q is not classified in compactSummary allowlist/cleared set", key)
		}
		if summaryAllowedKeys[key] && summaryClearedKeys[key] {
			t.Errorf("sessionResponse JSON key %q is in both sets", key)
		}
	}

	// Non-draft summary clears every detail field, clears prompt, strips each chat's reason, model and effort, and sets needsYou.
	ts := "2026-06-01T00:00:00Z"
	full := sessionResponse{
		Name: "s-1", Phase: "Running", Ready: true, URL: "https://x", Prompt: "secret brief",
		Summary: "title", Mode: "cli", Model: "pane-large", Effort: "high", Provider: "pane",
		Harness: "pane", AgentMode: "build", StartTime: &ts, Machine: "large", LastOOMKill: &ts,
		LastActive: &ts, CreatedAt: ts, OwnerName: "Alice", OwnerEmail: "alice@example.com",
		Packs: &packs.Header{}, WorkState: "building", ItemID: "i-1",
		Chat: "cht_own", Chats: map[string]chatStateResponse{"cht_own": {Activity: "waiting", ActivitySince: &ts,
			Subagents: 2, WaitingReason: "secret question", WaitingKind: "plan", Model: ptr("opus"), Effort: ptr("high")}},
		PendingQuestions: []pendingQuestionResponse{{ID: "q1"}}, PRs: []prResponse{{Repo: "r", Number: 1}},
		ParentRef: "p1", FeatureRef: "f1", ExposedURLs: map[string]string{"app": "https://a"},
		SessionKey: "chat-1", IdleTimeoutMinutes: 60, KeepWarm: true, KeepWarmUntil: &ts,
		RetainUntil: &ts, StorageSizeGi: 20, HasChat: true, Caps: &harnessCapsResponse{Fork: true},
	}
	compactSummary(&full)
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for k := range summaryClearedKeys {
		if _, present := got[k]; present {
			t.Errorf("cleared key %q leaked into summary JSON: %s", k, raw)
		}
	}
	if _, present := got["prompt"]; present {
		t.Errorf("non-draft prompt leaked into summary JSON: %s", raw)
	}
	if got["needsYou"] != true {
		t.Errorf("needsYou = %v, want true", got["needsYou"])
	}
	entry, _ := got["chats"].(map[string]any)["cht_own"].(map[string]any)
	if entry["activity"] != "waiting" || entry["waitingReason"] != nil || entry["model"] != nil || entry["effort"] != nil {
		t.Errorf("chat entry = %v, want its activity without reason, model or effort", entry)
	}

	// Draft preserves prompt and emits needsYou:false when no pending questions exist.
	draft := sessionResponse{Name: "", ItemID: "i-draft", Draft: true, Prompt: "draft brief", Mode: "cli", CreatedAt: ts}
	compactSummary(&draft)
	rawDraft, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	var gotDraft map[string]any
	if err := json.Unmarshal(rawDraft, &gotDraft); err != nil {
		t.Fatal(err)
	}
	if gotDraft["prompt"] != "draft brief" || gotDraft["needsYou"] != false {
		t.Fatalf("draft summary = %v, want prompt and needsYou:false", gotDraft)
	}

	// ReadSummary overlay ORs NeedsYou into compacted row and prunes non-summary record keys.
	h := newTestHandler(t)
	if err := h.SessionPoints().Register("ov", extpoints.Contribution{Overlays: []moduleapi.SessionOverlay{{
		Keys: []string{"badge"},
		Read: func(context.Context, moduleapi.Viewer, []moduleapi.OverlayRow) ([]map[string]any, error) {
			return nil, nil
		},
		ReadSummary: func(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]moduleapi.SessionSummaryPatch, error) {
			out := make([]moduleapi.SessionSummaryPatch, len(rows))
			for i := range out {
				out[i] = moduleapi.SessionSummaryPatch{
					NeedsYou: true,
					Fields:   map[string]json.RawMessage{"badge": json.RawMessage(`"ok"`), "undeclared": json.RawMessage(`1`)},
				}
			}
			return out, nil
		},
	}}}); err != nil {
		t.Fatal(err)
	}
	r := &row{resp: sessionResponse{Name: "session-a", Mode: "cli", CreatedAt: ts}}
	_ = r.resp.setExtra("staleRecordKey", "drop-me")
	h.render(context.Background(), moduleapi.Viewer{}, []*row{r}, renderOpts{
		CardOptions: moduleapi.CardOptions{WorkRecord: true, Pending: true, HasChat: true},
		summary:     true,
	})
	if r.resp.NeedsYou == nil || !*r.resp.NeedsYou {
		t.Fatalf("NeedsYou = %v, want true from ReadSummary overlay", r.resp.NeedsYou)
	}
	if string(r.resp.extra["badge"]) != `"ok"` {
		t.Fatalf("extra[badge] = %s, want \"ok\"", r.resp.extra["badge"])
	}
	if _, ok := r.resp.extra["staleRecordKey"]; ok {
		t.Fatalf("non-summary extra key was not pruned: %v", r.resp.extra)
	}
	if _, ok := r.resp.extra["undeclared"]; ok {
		t.Fatalf("undeclared overlay key was not dropped: %v", r.resp.extra)
	}
}
