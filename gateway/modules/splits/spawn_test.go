package splits

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// POST /agent/spawn parks a split a human must approve, spawns a small one at once, and
// refuses a malformed one, answering in core's shapes.
func TestSpawnRoute(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		code       int
		status     string
		pending    bool
		children   int
		note       string
		claimed    bool
		shared     bool
	}{
		{name: "no goal", body: `{"subtasks":[{"goal":" "}]}`, code: http.StatusBadRequest},
		{name: "bad effort", body: `{"subtasks":[{"goal":"a","effort":"huge"}]}`, code: http.StatusBadRequest},
		{name: "a machine this deployment lacks", body: `{"subtasks":[{"goal":"a","machine":"gpu-l4"}]}`,
			code: http.StatusBadRequest},
		{name: "a high-memory child waits for a human", body: `{"subtasks":[{"goal":"a","machine":"highmem"}]}`,
			code: http.StatusOK, status: "awaiting-approval", pending: true},
		{name: "the standard machine spawns at once", body: `{"subtasks":[{"goal":"a","machine":"standard"}]}`,
			code: http.StatusOK, status: "auto-approved", children: 1, note: "Spawned 1 child session without approval"},
		{name: "a pinned model waits for a human", body: `{"subtasks":[{"goal":"a","model":"claude-opus-5-5"}]}`,
			code: http.StatusOK, status: "awaiting-approval", pending: true},
		{name: "a detached subtask waits for a human", body: `{"subtasks":[{"goal":"a","detached":true}]}`,
			code: http.StatusOK, status: "awaiting-approval", pending: true},
		{name: "a small split spawns at once", body: `{"subtasks":[{"goal":"a"},{"goal":"b"}]}`,
			code: http.StatusOK, status: "auto-approved", children: 2, note: "Spawned 2 child sessions without approval"},
		{name: "a claimed conversation conducts children", body: `{"subtasks":[{"goal":"a"}]}`, claimed: true,
			code: http.StatusOK, status: "auto-approved", children: 1, note: "Spawned 1 child session without approval"},
		{name: "a shared vessel parks its split for owner approval", body: `{"subtasks":[{"goal":"a"}]}`, shared: true,
			code: http.StatusOK, status: "awaiting-approval", pending: true},
		{name: "an oversized JSON body is refused", body: `{"subtasks":[{"goal":"` + strings.Repeat("a", maxSplitBodyBytes) + `"}]}`,
			code: http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSplitsTest(t, "caller")
			if tc.claimed {
				s.work.Conversations = []string{s.name("caller")}
			} else {
				s.track("caller")
			}
			pol := sharedpolicy.Private()
			if tc.shared {
				pol = sharedpolicy.ForTestShared("splits")
			}
			caller := &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: s.name("caller"), VesselOwnerID: owner, VesselOwnerEmail: owner, SharedPolicy: pol}
			rec := s.host.Do(caller, http.MethodPost, "/agent/spawn", tc.body)
			if rec.Code != tc.code {
				t.Fatalf("answered %d %s, want %d", rec.Code, rec.Body, tc.code)
			}
			if tc.status == "" {
				return
			}
			var resp SpawnResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Status != tc.status || resp.FeatureRef != s.name("caller") {
				t.Fatalf("answer %s (%v), want status %s", rec.Body, err, tc.status)
			}
			if tc.shared && !strings.Contains(resp.Gated, "shared session") {
				t.Fatalf("shared split Gated = %q, want mention of shared session", resp.Gated)
			}
			if pending, err := s.store.HasPending(context.Background(), s.name("caller")); err != nil || pending != tc.pending {
				t.Fatalf("pending = %v (%v), want %v", pending, err, tc.pending)
			}
			if got := len(s.parents("child1", "child2")); got != tc.children {
				t.Fatalf("%d children placed, want %d", got, tc.children)
			}
			notes := s.host.Notes()
			if (tc.note == "") != (len(notes) == 0) || (tc.note != "" && !strings.HasPrefix(notes[0].Text, tc.note)) {
				t.Fatalf("notes = %+v, want %q", notes, tc.note)
			}
		})
	}
}

// A split's chat notes: a message names its target, an auto-approved split its children, a
// parked one nothing (it renders as a proposal card).
func TestDescribers(t *testing.T) {
	for _, tc := range []struct {
		describe   moduleapi.Describer
		body, resp string
		want       string
	}{
		{describe: describeMessage, body: `{"target":"parent","message":"blocked on\n the schema"}`, want: "Sent to parent: blocked on the schema"},
		{describe: describeSpawn, resp: `{"status":"awaiting-approval","count":2}`},
		{describe: describeSpawn, resp: `{"status":"auto-approved","spawned":[{"name":"node-a","goal":"API"},{"name":"node-b","goal":"UI"}]}`,
			want: "Spawned 2 child sessions without approval (within the feature's 5 auto-approved vessels, depth 3): API; UI"},
	} {
		got, _, ok := tc.describe(moduleapi.AgentCall{Body: []byte(tc.body), Resp: []byte(tc.resp)})
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("note = %q (%v), want %q", got, ok, tc.want)
		}
	}
}
