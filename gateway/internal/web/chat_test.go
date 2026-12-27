package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
)

// ownChat is cliVessel's own chat; otherChat runs in pane otherPane once withOtherChat opens it.
const (
	ownChat   = "cht_own"
	otherChat = "cht_other"
	otherPane = "chat-7"
)

func withOtherChat(v *poseidonv1alpha1.Vessel) *poseidonv1alpha1.Vessel {
	v.OpenChat(otherChat, otherPane)
	return v
}

func cliVessel(name string, phase poseidonv1alpha1.VesselPhase) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			Harness: agentstest.Harness,
			Chat:    ownChat,
		},
		Status: poseidonv1alpha1.VesselStatus{Phase: phase, PodName: name},
	}
}

func newChatHandler(t *testing.T, withRealRouter bool, vessels ...*poseidonv1alpha1.Vessel) *Handler {
	t.Helper()
	opts := []webTestOption{withVesselStatus(), withVessels(vessels...)}
	if !withRealRouter {
		opts = append(opts, withoutRouter())
	}
	h, _ := newWebTest(t, opts...)
	return h
}

func post(t *testing.T, h *Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := signedRequest(http.MethodPost, path, strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, req)
	return rr
}

// Each chat control mutates the Vessel CR status through the real router; an empty model
// or effort is still recorded, an explicit reset distinct from never-set.
func TestChatControlsReachTheRouter(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		phase      poseidonv1alpha1.VesselPhase
		body       string
		check      func(*testing.T, *poseidonv1alpha1.Vessel)
	}{
		{"prompt", "prompt", poseidonv1alpha1.VesselPhaseRunning, `{"prompt":"do the thing"}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if len(v.Status.PendingPrompts) != 1 || v.Status.PendingPrompts[0].Prompt != "do the thing" || v.Status.PendingPrompts[0].Source != "web" {
				t.Fatalf("PendingPrompts = %+v", v.Status.PendingPrompts)
			}
		}},
		{"prompt to another chat", "prompt", poseidonv1alpha1.VesselPhaseRunning, `{"prompt":"hi there","chatId":"cht_other"}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if len(v.Status.PendingPrompts) != 1 || v.Status.PendingPrompts[0].SessionKey != otherPane {
				t.Fatalf("PendingPrompts = %+v", v.Status.PendingPrompts)
			}
		}},
		{"wake", "wake", poseidonv1alpha1.VesselPhaseSleeping, ``, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if v.Status.LastActivityTime == nil {
				t.Fatal("wake did not stamp LastActivityTime")
			}
		}},
		{"restart", "restart", poseidonv1alpha1.VesselPhaseRunning, ``, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if v.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping || v.Status.LastActivityTime == nil {
				t.Fatalf("restart status = %+v", v.Status)
			}
		}},
		{"interrupt", "interrupt", poseidonv1alpha1.VesselPhaseRunning, `{"chatId":"cht_other"}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if len(v.Status.PendingPrompts) != 1 || !v.Status.PendingPrompts[0].Interrupt || v.Status.PendingPrompts[0].SessionKey != otherPane {
				t.Fatalf("PendingPrompts = %+v", v.Status.PendingPrompts)
			}
		}},
		{"interrupt without a body targets the own chat", "interrupt", poseidonv1alpha1.VesselPhaseRunning, ``, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if len(v.Status.PendingPrompts) != 1 || !v.Status.PendingPrompts[0].Interrupt || v.Status.PendingPrompts[0].SessionKey != "" {
				t.Fatalf("PendingPrompts = %+v", v.Status.PendingPrompts)
			}
		}},
		{"approve plan", "approve-plan", poseidonv1alpha1.VesselPhaseRunning, `{"chatId":"cht_other"}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if len(v.Status.PendingPrompts) != 1 || !v.Status.PendingPrompts[0].Approve || v.Status.PendingPrompts[0].SessionKey != otherPane {
				t.Fatalf("PendingPrompts = %+v", v.Status.PendingPrompts)
			}
		}},
		{"resend", "resend", poseidonv1alpha1.VesselPhaseRunning, `{"chatId":"cht_other"}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			q := v.Status.PendingPrompts
			if len(q) != 1 || q[0].Prompt != "the whole prompt" || q[0].Source != "relay" || len(q[0].Images) != 1 || q[0].SessionKey != otherPane || q[0].Attempts != 0 {
				t.Fatalf("PendingPrompts = %+v", q)
			}
			if c := v.Status.Chats[otherChat]; c.Undelivered != nil || c.Activity != poseidonv1alpha1.VesselActivityIdle || c.WaitingReason != "" {
				t.Fatalf("other chat = %+v, want its failed delivery cleared", c)
			}
		}},
		{"compact", "compact", poseidonv1alpha1.VesselPhaseRunning, `{"chatId":"cht_other"}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if len(v.Status.PendingPrompts) != 1 || !v.Status.PendingPrompts[0].Compact || v.Status.PendingPrompts[0].SessionKey != otherPane {
				t.Fatalf("PendingPrompts = %+v", v.Status.PendingPrompts)
			}
		}},
		{"model", "model", poseidonv1alpha1.VesselPhaseRunning, `{"model":"pane-large","chatId":"cht_other"}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if got := v.ChatModel(otherChat); got != "pane-large" {
				t.Fatalf("model = %q, chats = %+v", got, v.Status.Chats)
			}
		}},
		{"empty model", "model", poseidonv1alpha1.VesselPhaseRunning, `{"model":""}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if c := v.Status.Chats[ownChat]; c.Model == nil || *c.Model != "" {
				t.Fatalf("own chat = %+v, want an explicit empty model", c)
			}
		}},
		{"effort", "effort", poseidonv1alpha1.VesselPhaseRunning, `{"effort":"max","chatId":"cht_other"}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if got := v.ChatEffort(otherChat); got != "max" {
				t.Fatalf("effort = %q, chats = %+v", got, v.Status.Chats)
			}
		}},
		{"empty effort", "effort", poseidonv1alpha1.VesselPhaseRunning, `{"effort":""}`, func(t *testing.T, v *poseidonv1alpha1.Vessel) {
			if c := v.Status.Chats[ownChat]; c.Effort == nil || *c.Effort != "" {
				t.Fatalf("own chat = %+v, want an explicit empty effort", c)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := withOtherChat(cliVessel("session-1", tc.phase))
			if tc.path == "resend" {
				v.SetDeliveryFailed(otherChat, "not delivered", poseidonv1alpha1.QueuedPrompt{
					ID: "q1", Prompt: "the whole prompt", Source: "relay", SessionKey: otherPane, Attempts: 8,
					Images: []poseidonv1alpha1.QueuedImage{{ID: "img", Path: "/tmp/img"}},
				}, metav1.Now())
			}
			h := newChatHandler(t, true, v)

			rr := post(t, h, "/api/sessions/session-1/"+tc.path, tc.body)
			if rr.Code != http.StatusAccepted {
				t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
			}
			tc.check(t, readVessel(t, h, "session-1"))
		})
	}
}

// Every chat write checks the signed-in user itself, so each is 401 when anonymous;
// with no chat store wired there is nothing to act on, a clean 404 rather than a 500.
func TestChatWritesNeedAUserAndAStore(t *testing.T) {
	for _, tc := range []struct {
		method, path, body string
		authed             bool
		wantStatus         int
	}{
		{http.MethodDelete, "/api/chats/some-id", "", false, http.StatusUnauthorized},
		{http.MethodDelete, "/api/chats/some-id", "", true, http.StatusNotFound},
		{http.MethodPatch, "/api/chats/some-id", `{"title":"new name"}`, false, http.StatusUnauthorized},
		{http.MethodPatch, "/api/chats/some-id", `{"title":"   "}`, true, http.StatusBadRequest},
		{http.MethodPatch, "/api/chats/some-id", `{"title":"new name"}`, true, http.StatusNotFound},
		{http.MethodPost, "/api/chats/some-id/complete", "", false, http.StatusUnauthorized},
		{http.MethodDelete, "/api/chats/some-id/complete", "", false, http.StatusUnauthorized},
		{http.MethodPost, "/api/chats/some-id/complete", "", true, http.StatusNotFound},
		{http.MethodDelete, "/api/chats/some-id/complete", "", true, http.StatusNotFound},
		{http.MethodPost, "/api/chats/some-id/retitle", "", false, http.StatusUnauthorized},
		{http.MethodPost, "/api/chats/some-id/retitle", "", true, http.StatusNotFound},
	} {
		h := newChatHandler(t, true)
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.authed {
			req = authed(req, "auth0|x", "riley@example.com")
		}
		rr := httptest.NewRecorder()
		h.HandleChats(rr, req)
		if rr.Code != tc.wantStatus {
			t.Errorf("%s %s %s (authed %v) = %d, want %d: %s", tc.method, tc.path, tc.body, tc.authed, rr.Code, tc.wantStatus, rr.Body.String())
		}
	}
}

// A refused control mutates nothing on the Vessel: a blank prompt or an effort off the ladder is 400,
// and no router or hub is 503.
func TestChatControlsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
		router                   bool
		want                     int
	}{
		{"blank prompt", http.MethodPost, "/api/sessions/session-1/prompt", `{"prompt":"   "}`, true, http.StatusBadRequest},
		{"unknown effort", http.MethodPost, "/api/sessions/session-1/effort", `{"effort":"turbo"}`, true, http.StatusBadRequest},
		{"unknown chat", http.MethodPost, "/api/sessions/session-1/prompt", `{"prompt":"hi","chatId":"cht_nope"}`, true, http.StatusNotFound},
		{"nothing to resend", http.MethodPost, "/api/sessions/session-1/resend", ``, true, http.StatusConflict},
		{"no router", http.MethodPost, "/api/sessions/session-1/prompt", `{"prompt":"hi"}`, false, http.StatusServiceUnavailable},
		{"stream without a hub", http.MethodGet, "/api/chats/some-id/stream", "", true, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newChatHandler(t, tc.router, cliVessel("session-1", poseidonv1alpha1.VesselPhaseRunning))
			rr := httptest.NewRecorder()
			req := signedRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if strings.HasPrefix(tc.path, "/api/chats/") {
				h.HandleChats(rr, req)
			} else {
				h.HandleSessions(rr, req)
			}
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			v := readVessel(t, h, "session-1")
			if len(v.Status.PendingPrompts) != 0 || len(v.Status.Chats) != 0 {
				t.Fatalf("a refused control mutated vessel status: %+v", v.Status)
			}
		})
	}
}
