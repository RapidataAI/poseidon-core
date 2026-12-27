package memory

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

// A vessel syncs its owner's memory, whoever authored the chat; nobody else's changes.
func TestSyncIsTheVesselOwners(t *testing.T) {
	mem := &moduletest.Memories{}
	mem.Sync("other@example.com", map[string]string{"MEMORY.md": "theirs"})
	h := moduletest.New(t, New(), moduletest.WithMemory(mem))
	v := &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "ves-memory", VesselOwnerID: "owner@example.com"}
	call := func(method, body string) (int, usermemory.State) {
		rec := h.Do(v, method, "/agent/memory", body)
		var out usermemory.State
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if c, s := call(http.MethodGet, ""); c != http.StatusOK || s.Owner != "owner@example.com" || len(s.Files) != 0 {
		t.Fatalf("empty get = %d %+v", c, s)
	}
	if c, s := call(http.MethodPost, `{"put":[{"path":"MEMORY.md","body":"- [Role](role.md)"},{"path":"role.md","body":"PM"}]}`); c != http.StatusOK || len(s.Files) != 2 {
		t.Fatalf("put = %d %+v", c, s)
	}
	if c, s := call(http.MethodPost, `{"delete":["role.md"]}`); c != http.StatusOK || len(s.Files) != 1 || s.Rev != 2 {
		t.Fatalf("delete = %d %+v", c, s)
	}
	for body, want := range map[string]int{`{"put":[{"path":"../x.md","body":"x"}]}`: http.StatusBadRequest, `not json`: http.StatusBadRequest} {
		if c, _ := call(http.MethodPost, body); c != want {
			t.Errorf("POST %s = %d, want %d", body, c, want)
		}
	}
	if c, s := call(http.MethodPost, `{"base":1,"put":[{"path":"MEMORY.md","body":"fresh"}]}`); c != http.StatusOK || s.Rev != 3 {
		t.Errorf("base whose paths did not move = %d %+v", c, s)
	}
	if c, _ := call(http.MethodPost, `{"base":2,"put":[{"path":"MEMORY.md","body":"stale"}]}`); c != http.StatusConflict {
		t.Errorf("stale base = %d, want 409", c)
	}
	if c, _ := call(http.MethodDelete, ""); c != http.StatusMethodNotAllowed {
		t.Errorf("DELETE = %d, want 405", c)
	}
	if r := mem.Revisions("owner@example.com")[1]; r.Vessel != "ves-memory" || r.Label != "" {
		t.Errorf("sync revision = %+v", r)
	}
	if _, f, _ := mem.Read(t.Context(), "other@example.com"); len(f) != 1 || f[0].Body != "theirs" {
		t.Errorf("another owner's memory changed: %v", f)
	}
	if n := h.Notes(); len(n) != 0 {
		t.Errorf("a sync posted notes: %+v", n)
	}
}

// Settings › You edits, deletes and reverts the signed-in person's memory, each as their own revision.
func TestSettingsEditsAndRevertsYourMemory(t *testing.T) {
	mem := &moduletest.Memories{}
	h := moduletest.New(t, New(), moduletest.WithMemory(mem))
	v := &moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard, UserID: "ann@example.com"}
	call := func(method, target, body string) (int, view) {
		rec := h.Do(v, method, target, body)
		var out view
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if c, s := call(http.MethodGet, "/api/memory", ""); c != http.StatusOK || s.Pack != "memory/ann@example.com" || s.Rev != 0 {
		t.Fatalf("empty get = %d %+v", c, s)
	}
	call(http.MethodPut, "/api/memory/files/MEMORY.md", `{"body":"- [Role](role.md)"}`)
	if c, s := call(http.MethodPut, "/api/memory/files/role.md", `{"body":"Engineer"}`); c != http.StatusOK || s.Rev != 2 || len(s.Files) != 2 {
		t.Fatalf("put = %d %+v", c, s)
	}
	if c, s := call(http.MethodDelete, "/api/memory/files/role.md", ""); c != http.StatusOK || len(s.Files) != 1 {
		t.Fatalf("delete = %d %+v", c, s)
	}
	if c, s := call(http.MethodPost, "/api/memory/revert", `{"rev":2}`); c != http.StatusOK || s.Rev != 4 || len(s.Files) != 2 {
		t.Fatalf("revert to 2 = %d %+v", c, s)
	}
	for _, c := range []struct {
		method, target, body string
		want                 int
	}{
		{http.MethodPut, "/api/memory/files/notes.txt", `{"body":"x"}`, http.StatusBadRequest},
		{http.MethodPost, "/api/memory/revert", `{"rev":99}`, http.StatusNotFound},
		{http.MethodPost, "/api/memory/revert", `{}`, http.StatusBadRequest},
		{http.MethodGet, "/api/memory/other", "", http.StatusNotFound},
	} {
		if got, _ := call(c.method, c.target, c.body); got != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.target, got, c.want)
		}
	}
	if r := mem.Revisions("ann@example.com")[3]; r.Vessel != "" {
		t.Errorf("a hand edit was credited to vessel %q", r.Vessel)
	}
	if rec := h.Do(&moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard}, http.MethodGet, "/api/memory", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("signed out = %d, want 401", rec.Code)
	}
}
