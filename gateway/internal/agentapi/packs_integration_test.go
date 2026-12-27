package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/authztest"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	gwpacks "github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// An agent publishes a pack as its vessel's owner, recorded as an agent revision.
func TestPacksPublishIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	const ownerEmail, authorEmail = "packs-agent-owner@example.com", "packs-agent-author@example.com"
	const orgPack, adminEmail = "org/packs-agent-test", "packs-agent-admin@example.com"
	emails := []string{ownerEmail, authorEmail, adminEmail}
	_, _ = database.Pool.Exec(ctx, "DELETE FROM users WHERE email = ANY($1)", emails)
	ids := map[string]string{}
	for _, e := range emails {
		var id string
		if err := database.Pool.QueryRow(ctx, "INSERT INTO users (email, display_name) VALUES ($1, $1) RETURNING id::text",
			e).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[e] = id
	}
	owner, author, admin := ids[ownerEmail], ids[authorEmail], ids[adminEmail]
	pack := gwpacks.UserPack(author)
	clean := func() {
		_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_files WHERE pack = ANY($1)", []string{pack, orgPack})
		_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_revisions WHERE pack = ANY($1)", []string{pack, orgPack})
	}
	clean()
	t.Cleanup(clean)
	actions := &fakeActions{}
	chats := &fakeChatAuthors{authors: map[string]string{
		chatstore.SourceDashboard + "|chat-pub":   author,
		chatstore.SourceDashboard + "|chat-other": author,
		chatstore.SourceDashboard + "|chat-guest": owner,
		chatstore.SourceDashboard + "|chat-admin": admin,
	}}
	store := gwpacks.NewStore(database)
	store.Permits = authztest.New(chatstore.New(database), adminEmail).Service().Can
	h := &PacksHandler{Store: store, Chats: chats, Actions: actions}
	v := vesForked("ves-pub", "secret", "chat-pub")
	v.Annotations[vessel.ChatSessionAnnotationPrefix+"chat-other"] = chatstore.SourceDashboard + "|chat-other"
	v.Spec.OwnerID, v.Spec.OwnerEmail = author, authorEmail
	vOther := vesForked("ves-other", "secret", "chat-other")
	vOther.Spec.OwnerID, vOther.Spec.OwnerEmail = owner, ownerEmail

	pol := sharedpolicy.Private()
	callWith := func(caller *poseidonv1alpha1.Vessel, method, path, body, sessionHdr string) (int, map[string]any) {
		if ok, why := checkSharedRoute(pol, method, path); !ok {
			return http.StatusForbidden, map[string]any{"error": why}
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if sessionHdr != "" {
			req.Header.Set("X-Poseidon-Session", sessionHdr)
		}
		ctx := WithSharedPolicy(context.WithValue(req.Context(), vesselContextKey{}, caller), pol)
		req = req.WithContext(ctx)
		w := httptest.NewRecorder()
		h.HandleFiles(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	callAs := func(caller *poseidonv1alpha1.Vessel, method, path, body string) (int, map[string]any) {
		return callWith(caller, method, path, body, "")
	}
	call := func(method, path, body string) (int, map[string]any) { return callAs(v, method, path, body) }
	skill := `"skills/demo/SKILL.md": "---\nname: demo\ndescription: Demo skill. Use for the publish test.\n---\n\n# Demo\n"`

	if c, out := call(http.MethodGet, "/agent/packs/"+pack+"?sessionKey=chat-pub", ""); c != http.StatusOK || out["rev"] != float64(0) {
		t.Fatalf("GET before any revision: %d %v", c, out)
	}
	mcp1 := `"mcp/demo.yaml": "url: https://one.example/mcp\nauth: oauth\n"`
	mcp2 := `"mcp/demo.yaml": "url: https://two.example/mcp\nauth: oauth\n"`
	mcp3 := `"mcp/other.yaml": "url: https://three.example/mcp\nauth: oauth\n"`
	c, out := call(http.MethodPost, "/agent/packs/"+pack, `{"baseRev":0,"message":"add demo","sessionKey":"chat-pub","files":{`+skill+`}}`)
	if c != http.StatusOK || out["rev"] != float64(1) || out["state"] != gwpacks.StateLive || out["actingAs"] != author {
		t.Fatalf("a skill goes live at once: %d %v", c, out)
	}
	c, out = call(http.MethodPost, "/agent/packs/"+pack, `{"baseRev":1,"message":"add mcp","sessionKey":"chat-pub","files":{`+mcp1+`}}`)
	if c != http.StatusAccepted || out["rev"] != float64(2) || out["state"] != gwpacks.StateProposed {
		t.Fatalf("an mcp/ file is a proposal: %d %v", c, out)
	}
	if c, out := call(http.MethodGet, "/agent/packs/"+pack+"?sessionKey=chat-pub", ""); c != http.StatusOK || out["rev"] != float64(1) {
		t.Errorf("a proposal went live: %d %v", c, out)
	}
	// Re-proposing an overlapping file from the same session auto-withdraws rev 2.
	c, out = call(http.MethodPost, "/agent/packs/"+pack, `{"baseRev":1,"message":"revise mcp","sessionKey":"chat-pub","files":{`+mcp1+`}}`)
	if c != http.StatusAccepted || out["rev"] != float64(3) || fmt.Sprint(out["withdrawnRevs"]) != "[2]" {
		t.Fatalf("superseding proposal: %d %v", c, out)
	}
	// A non-overlapping proposal from the same session keeps rev 3 pending, and can be explicitly withdrawn.
	c, out = call(http.MethodPost, "/agent/packs/"+pack, `{"baseRev":1,"message":"other mcp","sessionKey":"chat-pub","files":{`+mcp3+`}}`)
	if c != http.StatusAccepted || out["rev"] != float64(4) || out["withdrawnRevs"] != nil {
		t.Fatalf("non-overlapping proposal: %d %v", c, out)
	}
	if c, _ := callAs(vOther, http.MethodDelete, "/agent/packs/"+pack+"/proposals/4", ""); c != http.StatusNotFound {
		t.Errorf("withdrawing another vessel's proposal = %d, want 404", c)
	}
	if c, _ := callWith(v, http.MethodDelete, "/agent/packs/"+pack+"/proposals/4", "", "chat-other"); c != http.StatusNotFound {
		t.Errorf("withdrawing another session's proposal on the same vessel = %d, want 404", c)
	}
	if c, out := call(http.MethodDelete, "/agent/packs/"+pack+"/proposals/4", ""); c != http.StatusOK || out["state"] != gwpacks.StateWithdrawn {
		t.Fatalf("explicit withdraw: %d %v", c, out)
	}
	if c, _ := call(http.MethodDelete, "/agent/packs/"+pack+"/proposals/4", ""); c != http.StatusNotFound {
		t.Errorf("withdrawing twice = %d, want 404", c)
	}
	// A different session on the same vessel proposing the same file leaves rev 3 pending so both compete.
	if c, out := call(http.MethodPost, "/agent/packs/"+pack, `{"baseRev":1,"sessionKey":"chat-other","files":{`+mcp2+`}}`); c != http.StatusAccepted || out["rev"] != float64(5) || out["withdrawnRevs"] != nil {
		t.Fatalf("competing proposal: %d %v", c, out)
	}
	if pending, err := h.Store.PendingProposals(ctx, author); err != nil || len(pending) != 2 {
		t.Fatalf("pending = %+v, %v; want revs 3 and 5", pending, err)
	}
	human := gwpacks.Author{ID: author, Kind: gwpacks.KindHuman}
	prop, applied, err := h.Store.Decide(ctx, pack, 3, human, true, nil)
	if err != nil || prop.State != gwpacks.StateApproved || applied.Rev != 6 || prop.AppliedRev != 6 || prop.SessionKey != "chat-pub" {
		t.Fatalf("approve = %+v, %+v, %v", prop, applied, err)
	}
	if _, _, err := h.Store.Decide(ctx, pack, 3, human, false, nil); !errors.Is(err, gwpacks.ErrNotProposed) {
		t.Errorf("deciding twice: %v", err)
	}
	if prop, _, err := h.Store.Decide(ctx, pack, 5, human, true, nil); !errors.Is(err, gwpacks.ErrOutdated) || prop.State != gwpacks.StateOutdated {
		t.Errorf("approving over a changed file = %+v, %v; want outdated", prop, err)
	}
	if c, out := call(http.MethodPost, "/agent/packs/"+pack, `{"baseRev":1,"sessionKey":"chat-pub","files":{`+skill+`}}`); c != http.StatusConflict || out["currentRev"] != float64(6) {
		t.Errorf("stale publish: %d %v", c, out)
	}
	if c, _ := call(http.MethodPost, "/agent/packs/"+pack, `{"baseRev":6,"sessionKey":"chat-pub","files":{"skills/bad/SKILL.md":"no frontmatter"}}`); c != http.StatusUnprocessableEntity {
		t.Errorf("lint failure: %d", c)
	}
	c, out = call(http.MethodPost, "/agent/packs/"+orgPack, `{"baseRev":0,"sessionKey":"chat-pub","files":{`+skill+`}}`)
	if c != http.StatusAccepted || out["state"] != gwpacks.StateProposed || !strings.Contains(fmt.Sprint(out["next"]), "Inbox") {
		t.Fatalf("a non-admin's org pack change, even a skill, is a proposal for an admin: %d %v", c, out)
	}
	orgRev := int64(out["rev"].(float64))
	for who, want := range map[string]bool{author: false, admin: true} {
		pending, err := h.Store.PendingProposals(ctx, who)
		found := slices.ContainsFunc(pending, func(r gwpacks.Revision) bool { return r.Pack == orgPack && r.Rev == orgRev })
		if err != nil || found != want {
			t.Errorf("org proposal in %s's inbox = %v (%v); want %v", who, found, err, want)
		}
	}
	if prop, _, err := h.Store.Decide(ctx, orgPack, orgRev, gwpacks.Author{ID: admin, Kind: gwpacks.KindHuman}, true, nil); err != nil || prop.State != gwpacks.StateApproved {
		t.Errorf("admin approves the org proposal = %+v, %v", prop, err)
	}
	if c, _ := call(http.MethodPost, "/agent/packs/user/someone", `{"baseRev":0,"files":{`+skill+`}}`); c != http.StatusForbidden {
		t.Errorf("someone else's user pack: %d", c)
	}
	v.Annotations[vessel.ChatSessionAnnotationPrefix+"chat-guest"] = chatstore.SourceDashboard + "|chat-guest"
	pol = sharedpolicy.ForTestShared(sharedpolicy.CapPersonalPacks)
	for _, key := range []string{"chat-guest", "chat-pub", ""} {
		if c, _ := call(http.MethodPost, "/agent/packs/"+pack, `{"baseRev":6,"sessionKey":"`+key+`","files":{`+skill+`}}`); c != http.StatusForbidden {
			t.Errorf("publishing the owner's pack from session %q on a shared vessel: %d, want 403", key, c)
		}
	}
	if c, _ := call(http.MethodGet, "/agent/packs/"+pack+"?sessionKey=chat-pub", ""); c != http.StatusOK {
		t.Errorf("GET user pack when personal-packs allowed: %d, want 200", c)
	}
	pol = sharedpolicy.ForTestShared()
	if c, _ := call(http.MethodGet, "/agent/packs/"+pack+"?sessionKey=chat-pub", ""); c != http.StatusForbidden {
		t.Errorf("GET user pack when personal-packs denied: %d, want 403", c)
	}
	delete(v.Annotations, vessel.ChatSessionAnnotationPrefix+"chat-guest")
	vAdmin := vesForked("ves-admin", "secret", "chat-admin")
	vAdmin.Spec.OwnerID, vAdmin.Spec.OwnerEmail = admin, adminEmail
	for _, tc := range []struct {
		name string
		pol  *sharedpolicy.Policy
		want int
	}{
		{"an admin's org change on a shared vessel is a proposal", sharedpolicy.ForTestShared(), http.StatusAccepted},
		{"an admin alone on their vessel publishes an org change live", sharedpolicy.Private(), http.StatusOK},
	} {
		pol = tc.pol
		latest, _ := h.Store.LatestLive(ctx, []string{orgPack})
		body := fmt.Sprintf(`{"baseRev":%d,"files":{%s}}`, latest[orgPack].Rev, skill)
		if c, out := callAs(vAdmin, http.MethodPost, "/agent/packs/"+orgPack, body); c != tc.want ||
			(c == http.StatusAccepted && !strings.Contains(fmt.Sprint(out["next"]), "shared with another person")) {
			t.Errorf("%s: %d %v, want %d", tc.name, c, out, tc.want)
		}
	}
	pol = sharedpolicy.Private()
	if c, _ := call(http.MethodPost, "/agent/packs/team/growth", `{"baseRev":0,"sessionKey":"chat-pub","files":{`+skill+`}}`); c != http.StatusNotFound {
		t.Errorf("a team pack: %d, want 404", c)
	}
	files := map[string]any{}
	if c, out := call(http.MethodGet, "/agent/packs/"+pack+"?sessionKey=chat-pub", ""); c == http.StatusOK {
		files, _ = out["files"].(map[string]any)
	}
	if files["skills/demo/SKILL.md"] == nil || files["mcp/demo.yaml"] != "url: https://one.example/mcp\nauth: oauth\n" {
		t.Errorf("files after approval = %v", files)
	}
	want := []struct {
		key    string
		action chatstore.MsgAction
	}{
		{chatstore.SourceDashboard + "|chat-pub", chatstore.MsgAction{Kind: chatstore.ActionPackPublish, Pack: pack, Rev: 1}},
		{chatstore.SourceDashboard + "|chat-pub", chatstore.MsgAction{Kind: chatstore.ActionPackPropose, Pack: pack, Rev: 2}},
		{chatstore.SourceDashboard + "|chat-pub", chatstore.MsgAction{Kind: chatstore.ActionPackPropose, Pack: pack, Rev: 3}},
		{chatstore.SourceDashboard + "|chat-pub", chatstore.MsgAction{Kind: chatstore.ActionPackPropose, Pack: pack, Rev: 4}},
		{chatstore.SourceDashboard + "|chat-pub", chatstore.MsgAction{Kind: chatstore.ActionPackWithdrawn, Pack: pack, Rev: 4}},
		{chatstore.SourceDashboard + "|chat-other", chatstore.MsgAction{Kind: chatstore.ActionPackPropose, Pack: pack, Rev: 5}},
		{chatstore.SourceDashboard + "|chat-pub", chatstore.MsgAction{Kind: chatstore.ActionPackPropose, Pack: orgPack, Rev: orgRev}},
	}
	if len(actions.got) != len(want) {
		t.Fatalf("actions = %+v, want %+v", actions.got, want)
	}
	for i, a := range actions.got {
		if a.key != want[i].key || a.action != want[i].action {
			t.Errorf("action %d = %+v, want %+v", i, a, want[i])
		}
	}
	revs, err := h.Store.Revisions(ctx, pack)
	if err != nil || len(revs) != 6 {
		t.Fatalf("revisions = %v, %v", revs, err)
	}
	if r := revs[0]; r.State != gwpacks.StateLive || r.AuthorKind != gwpacks.KindHuman || r.AuthorEmail != authorEmail {
		t.Errorf("applied revision = %+v", r)
	}
	if r := revs[5]; r.AuthorEmail != authorEmail || r.AuthorKind != gwpacks.KindAgent || r.Vessel != "ves-pub" || r.Message != "add demo" {
		t.Errorf("agent revision = %+v", r)
	}
	for _, tc := range []struct {
		name   string
		caller *poseidonv1alpha1.Vessel
		method string
		path   string
		want   int
	}{
		{"owner lists revisions", v, http.MethodGet, "/agent/packs/" + pack + "/revisions?sessionKey=chat-pub", http.StatusOK},
		{"owner reads one revision", v, http.MethodGet, "/agent/packs/" + pack + "/revisions/1?sessionKey=chat-pub", http.StatusOK},
		{"missing revision", v, http.MethodGet, "/agent/packs/" + pack + "/revisions/99?sessionKey=chat-pub", http.StatusNotFound},
		{"another owner's personal pack", vOther, http.MethodGet, "/agent/packs/" + pack + "/revisions?sessionKey=chat-other", http.StatusForbidden},
		{"revisions are read-only", v, http.MethodPost, "/agent/packs/" + pack + "/revisions", http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if c, _ := callAs(tc.caller, tc.method, tc.path, ""); c != tc.want {
				t.Errorf("%s %s = %d, want %d", tc.method, tc.path, c, tc.want)
			}
		})
	}
	req := httptest.NewRequest(http.MethodGet, "/agent/packs/"+pack+"/revisions/1?sessionKey=chat-pub", nil)
	w := httptest.NewRecorder()
	h.HandleFiles(w, req.WithContext(WithSharedPolicy(context.WithValue(req.Context(), vesselContextKey{}, v), pol)))
	var changes struct {
		Revision gwpacks.Revision     `json:"revision"`
		Files    []gwpacks.FileChange `json:"files"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &changes); err != nil || changes.Revision.Message != "add demo" ||
		len(changes.Files) != 1 || changes.Files[0].Path != "skills/demo/SKILL.md" || changes.Files[0].Status != "added" {
		t.Errorf("revision 1 = %s", w.Body)
	}
}

// A profiled vessel still downloads its pinned bundle; only per-file reads refuse it.
func TestHandleBundleServesAProfiledVesselIntegration(t *testing.T) {
	h := &PacksHandler{Store: gwpacks.NewStore(dbtest.OpenDB(t))}
	v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Profile: "research-readonly", Snapshot: &poseidonv1alpha1.Snapshot{
		Packs: []poseidonv1alpha1.PackRef{{Name: "org/packs-profiled-absent", Rev: 14}},
	}}}
	r := httptest.NewRequest(http.MethodGet, "/agent/packs", nil)
	w := httptest.NewRecorder()
	h.HandleBundle(w, r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, v)))
	if w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
		t.Fatalf("profiled bundle = %d %s, want it served", w.Code, w.Body)
	}
}
