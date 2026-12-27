package splits

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// POST /agent/message reaches one level along the caller's own lineage, or a chat of the same
// owner in another tree; it injects the framed prompt and records the relay in the recipient's chat.
func TestMessageRoute(t *testing.T) {
	for _, tc := range []struct {
		name, from, target string
		message            string
		code               int
		to, key, relay     string
		reactivated        bool
		shared             bool
	}{
		{name: "up to the parent sentinel", from: "child", target: "parent", code: http.StatusNoContent, to: "conductor", relay: "child"},
		{name: "down to a direct child", from: "conductor", target: "child", code: http.StatusNoContent, to: "child", relay: "parent",
			reactivated: true},
		{name: "a root has no parent", from: "conductor", target: "parent", code: http.StatusBadRequest},
		{name: "a sibling is out of reach", from: "child", target: "sibling", code: http.StatusForbidden},
		{name: "across to another root of the owner", from: "child", target: "other", code: http.StatusNoContent, to: "other",
			relay: "peer"},
		{name: "across to an extra chat of the owner", from: "conductor", target: "cht_extra", code: http.StatusNoContent,
			to: "other", key: "k", relay: "peer"},
		{name: "a chat someone else opened", from: "conductor", target: "cht_foreign", code: http.StatusForbidden},
		{name: "an unknown chat", from: "conductor", target: "cht_none", code: http.StatusForbidden},
		{name: "an oversized message is refused", from: "child", target: "parent", message: strings.Repeat("x", maxForwardedMessage+1),
			code: http.StatusBadRequest},
		{name: "an oversized JSON body is refused", from: "child", target: "parent", message: strings.Repeat("x", maxSplitBodyBytes),
			code: http.StatusRequestEntityTooLarge},
		{name: "a shared child stamps SharedRelay on parent message", from: "child", target: "parent", shared: true,
			code: http.StatusNoContent, to: "conductor", relay: "child"},
		{name: "a shared conductor stamps SharedRelay on child message", from: "conductor", target: "child", shared: true,
			code: http.StatusNoContent, to: "child", relay: "parent", reactivated: true},
		{name: "a shared vessel stamps SharedRelay on peer message", from: "conductor", target: "cht_extra", shared: true,
			code: http.StatusNoContent, to: "other", key: "k", relay: "peer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSplitsTest(t, "conductor", "child", "sibling", "other")
			s.track("conductor")
			s.place("conductor", "child")
			s.place("conductor", "sibling")
			s.authors.Chats["cht_extra"] = moduleapi.ChatInfo{ID: "cht_extra", Vessel: s.name("other"), SessionKey: "k", AuthorID: owner}
			s.authors.Chats["cht_foreign"] = moduleapi.ChatInfo{ID: "cht_foreign", Vessel: s.name("other"), SessionKey: "f",
				AuthorID: "someone@example.com"}
			pol := sharedpolicy.Private()
			if tc.shared {
				pol = sharedpolicy.ForTestShared("message")
			}
			target := tc.target
			if target != "parent" && !strings.HasPrefix(target, "cht_") {
				target = s.name(target)
			}
			from := &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: s.name(tc.from), VesselOwnerID: owner, VesselOwnerEmail: owner, SharedPolicy: pol}
			msg := cmp.Or(tc.message, "heads up")
			rec := s.host.Do(from, http.MethodPost, "/agent/message", `{"target":"`+target+`","message":"`+msg+`"}`)
			if rec.Code != tc.code {
				t.Fatalf("answered %d %s, want %d", rec.Code, rec.Body, tc.code)
			}
			if tc.to == "" {
				return
			}
			inj := s.host.Injected()
			want := []moduleapi.Turn{{Origin: tc.relay, From: moduleapi.Person{Name: s.name(tc.from)}, Text: "heads up", SharedRelay: pol.Shared()}}
			if len(inj) != 1 || inj[0].To != (moduleapi.ChatRef{Vessel: s.name(tc.to), SessionKey: tc.key}) || inj[0].Relay != tc.relay ||
				!slices.Equal(inj[0].Turns, want) {
				t.Fatalf("delivered %+v", inj)
			}
			if tc.relay == "peer" && !strings.Contains(inj[0].Prompt, "/agent/session/"+s.name(tc.from)+"/transcript") {
				t.Fatalf("peer prompt names no transcript of the sender: %s", inj[0].Prompt)
			}
			if got := len(s.work.States()) == 1; got != tc.reactivated {
				t.Fatalf("work-states %+v, reactivated want %v", s.work.States(), tc.reactivated)
			}
		})
	}
}
