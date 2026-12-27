package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func postSleepSettings(t *testing.T, h *Handler, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := signedRequest(http.MethodPost, "/api/sessions/"+name+"/sleep-settings", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, req)
	return rr
}

func readVessel(t *testing.T, h *Handler, name string) *poseidonv1alpha1.Vessel {
	t.Helper()
	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(t.Context(), client.ObjectKey{Namespace: "poseidon", Name: name}, &v); err != nil {
		t.Fatalf("get vessel: %v", err)
	}
	return &v
}

func TestSleepSettingsIdleTimeout(t *testing.T) {
	h := newTestHandler(t, ownedVessel("session-1", "Alice", "alice@example.com"))

	if rr := postSleepSettings(t, h, "session-1", `{"idleTimeoutMinutes":240}`); rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := readVessel(t, h, "session-1").Spec.TimeoutMinutes; got != 240 {
		t.Fatalf("timeoutMinutes = %d, want 240", got)
	}

	// Out-of-schema values are rejected here rather than by the API server, so
	// the dashboard gets a message instead of an opaque admission error.
	for _, body := range []string{`{"idleTimeoutMinutes":0}`, `{"idleTimeoutMinutes":5000}`, `{"extendHours":-1}`, `{"extendHours":241}`, `{"retainDays":0}`, `{"retainDays":91}`} {
		if rr := postSleepSettings(t, h, "session-1", body); rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d", body, rr.Code)
		}
	}
	if got := readVessel(t, h, "session-1").Spec.KeepWarmUntil; got != nil {
		t.Fatalf("keepWarmUntil = %v, want nil after a rejected request", got)
	}
}

func TestSleepSettingsExtendAccumulates(t *testing.T) {
	h := newTestHandler(t, ownedVessel("session-1", "Alice", "alice@example.com"))

	before := time.Now()
	if rr := postSleepSettings(t, h, "session-1", `{"extendHours":2}`); rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}
	first := readVessel(t, h, "session-1").Spec.KeepWarmUntil
	if first == nil || first.Before(&metav1.Time{Time: before.Add(119 * time.Minute)}) {
		t.Fatalf("keepWarmUntil = %v, want ~2h out", first)
	}

	// A second extension stacks on the live deadline — two clicks of +2h buy
	// four hours, not two.
	if rr := postSleepSettings(t, h, "session-1", `{"extendHours":2}`); rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}
	second := readVessel(t, h, "session-1").Spec.KeepWarmUntil
	if second == nil || !second.After(first.Time) {
		t.Fatalf("second keepWarmUntil = %v, want later than %v", second, first)
	}
	if second.Sub(before) < 3*time.Hour+59*time.Minute {
		t.Fatalf("keepWarmUntil = %v, want ~4h out from %v", second, before)
	}

	// 0 cancels the pin outright.
	if rr := postSleepSettings(t, h, "session-1", `{"extendHours":0}`); rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := readVessel(t, h, "session-1").Spec.KeepWarmUntil; got != nil {
		t.Fatalf("keepWarmUntil = %v, want nil", got)
	}
}

// Every pin this endpoint writes has an end. A keepWarm in the body is not a
// way to ask for an open-ended one — the field is the dev-env's, and this
// surface must leave it exactly as it found it.
func TestSleepSettingsNeverPinsOpenEnded(t *testing.T) {
	h := newTestHandler(t, ownedVessel("session-1", "Alice", "alice@example.com"))

	if rr := postSleepSettings(t, h, "session-1", `{"keepWarm":true,"extendHours":3}`); rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}
	v := readVessel(t, h, "session-1")
	if v.Spec.KeepWarm {
		t.Fatal("keepWarm = true, want the request to have no say over it")
	}
	if v.Spec.KeepWarmUntil == nil {
		t.Fatal("keepWarmUntil = nil, want the extension applied")
	}
}

// The horizon is what stops a renewed pin from drifting into "forever".
func TestSleepSettingsClampsToHorizon(t *testing.T) {
	h := newTestHandler(t, ownedVessel("session-1", "Alice", "alice@example.com"))

	before := time.Now()
	for range 3 {
		if rr := postSleepSettings(t, h, "session-1", `{"extendHours":240}`); rr.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
		}
	}
	got := readVessel(t, h, "session-1").Spec.KeepWarmUntil
	if got == nil {
		t.Fatal("keepWarmUntil = nil, want a deadline")
	}
	if got.Sub(before) > maxWarmPinHorizon+time.Minute {
		t.Fatalf("keepWarmUntil = %v, want no further out than %v", got, maxWarmPinHorizon)
	}
}

// The response carries the settings back so the drawer re-renders from the
// server's view rather than its own optimistic guess.
func TestSleepSettingsResponseCarriesState(t *testing.T) {
	h := newTestHandler(t, ownedVessel("session-1", "Alice", "alice@example.com"))

	rr := postSleepSettings(t, h, "session-1", `{"idleTimeoutMinutes":120,"extendHours":1}`)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp sessionResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.IdleTimeoutMinutes != 120 {
		t.Fatalf("idleTimeoutMinutes = %d, want 120", resp.IdleTimeoutMinutes)
	}
	if resp.KeepWarmUntil == nil {
		t.Fatal("keepWarmUntil missing from the response")
	}
}

// A keep stacks on the live deadline and never reaches past 90 days from now.
func TestSleepSettingsRetain(t *testing.T) {
	h := newTestHandler(t, ownedVessel("session-1", "Alice", "alice@example.com"))
	const day = 24 * time.Hour
	before := time.Now()
	for _, tt := range []struct {
		body     string
		min, max time.Duration
	}{
		{`{"retainDays":30}`, 30*day - time.Minute, 30*day + time.Minute},
		{`{"retainDays":30}`, 60*day - time.Minute, 60*day + time.Minute},
		{`{"retainDays":90}`, 90*day - time.Minute, 90*day + time.Minute},
	} {
		if rr := postSleepSettings(t, h, "session-1", tt.body); rr.Code != http.StatusAccepted {
			t.Fatalf("%s: expected 202, got %d: %s", tt.body, rr.Code, rr.Body.String())
		}
		got := readVessel(t, h, "session-1").Spec.RetainUntil
		if got == nil || got.Sub(before) < tt.min || got.Sub(before) > tt.max {
			t.Fatalf("%s: retainUntil = %v, want %s–%s out", tt.body, got, tt.min, tt.max)
		}
	}
}
