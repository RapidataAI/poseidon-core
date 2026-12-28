package agentapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// devStack is a deployment's helm vessel.exposedPorts beside the platform's own.
var devStack = []poseidonv1alpha1.ExposedPort{{Name: "app", Port: 3001}}

func vesExposed(ports ...poseidonv1alpha1.ExposedPort) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-abc", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{ExposedPorts: ports},
		Status:     poseidonv1alpha1.VesselStatus{AuthTokenSecret: "session-abc-auth"},
	}
}

func serveExpose(t *testing.T, h *testHarness, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := &ExposeHandler{Router: h.router, BaseDomain: "poseidon.example", TCPDomain: "tcp.example"}
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer good-token")
	r.Header.Set(VesselHeader, "session-abc")
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleExpose)).ServeHTTP(w, r)
	return w
}

func exposedPorts(t *testing.T, c client.Client) map[string]int32 {
	t.Helper()
	var v poseidonv1alpha1.Vessel
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "session-abc"}, &v); err != nil {
		t.Fatal(err)
	}
	out := map[string]int32{}
	for _, p := range v.Spec.ExposedPorts {
		out[p.Name] = p.Port
	}
	return out
}

func TestExpose_AddRepointWithdraw(t *testing.T) {
	h := newHarness(t, vesExposed(append(moduleExposures(), devStack...)...), sec("session-abc-auth", "good-token"))

	w := serveExpose(t, h, http.MethodPost, "/agent/expose", `{"name":"mock","port":41234,"sso":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var resp ExposeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.URL != "https://mock.session-abc.poseidon.example" || resp.SSO {
		t.Fatalf("response = %+v", resp)
	}

	if w := serveExpose(t, h, http.MethodPost, "/agent/expose", `{"name":"app","port":41999}`); w.Code != http.StatusOK {
		t.Fatalf("re-point: %d %s", w.Code, w.Body)
	}
	if w := serveExpose(t, h, http.MethodDelete, "/agent/expose?name=mock", ""); w.Code != http.StatusOK {
		t.Fatalf("withdraw: %d %s", w.Code, w.Body)
	}

	w = serveExpose(t, h, http.MethodPost, "/agent/expose", `{"name":"mc","port":25565,"protocol":"tcp"}`)
	if _ = json.Unmarshal(w.Body.Bytes(), &resp); resp.URL != "tcp://session-abc.tcp.example:25565" || resp.SSO {
		t.Fatalf("tcp: %d %+v", w.Code, resp)
	}

	got := exposedPorts(t, h.client)
	if _, ok := got["mock"]; ok || got["app"] != 41999 || got["recording"] != 8930 || got["mc"] != 25565 || len(got) != 3 {
		t.Fatalf("exposedPorts = %v", got)
	}
}

func TestExpose_Rejects(t *testing.T) {
	full := append(moduleExposures(), devStack...)
	for i := len(full); i < vesselspec.MaxExposedPorts; i++ {
		full = append(full, poseidonv1alpha1.ExposedPort{Name: fmt.Sprintf("x%d", i), Port: int32(40000 + i)})
	}
	cases := []struct {
		name, method, target, body string
		ports                      []poseidonv1alpha1.ExposedPort
		want                       int
	}{
		{"editor port", http.MethodPost, "/agent/expose", `{"name":"ide","port":8931,"sso":false}`, nil, http.StatusBadRequest},
		{"platform name", http.MethodPost, "/agent/expose", `{"name":"code","port":41000}`, nil, http.StatusBadRequest},
		{"bad label", http.MethodPost, "/agent/expose", `{"name":"My_App","port":41000}`, nil, http.StatusBadRequest},
		{"privileged port", http.MethodPost, "/agent/expose", `{"name":"web","port":80}`, nil, http.StatusBadRequest},
		{"tcp with sso", http.MethodPost, "/agent/expose", `{"name":"mc","port":25565,"protocol":"tcp","sso":true}`, nil, http.StatusBadRequest},
		{"unknown protocol", http.MethodPost, "/agent/expose", `{"name":"mc","port":25565,"protocol":"udp"}`, nil, http.StatusBadRequest},
		{"full", http.MethodPost, "/agent/expose", `{"name":"one-more","port":41000}`, full, http.StatusConflict},
		{"withdraw platform", http.MethodDelete, "/agent/expose?name=recording", "", nil, http.StatusBadRequest},
		{"withdraw missing", http.MethodDelete, "/agent/expose?name=nope", "", nil, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, vesExposed(tc.ports...), sec("session-abc-auth", "good-token"))
			if w := serveExpose(t, h, tc.method, tc.target, tc.body); w.Code != tc.want {
				t.Fatalf("got %d (%s), want %d", w.Code, strings.TrimSpace(w.Body.String()), tc.want)
			}
		})
	}
}

// moduleExposures is what a vessel with the browser module mounted was stamped with.
func moduleExposures() []poseidonv1alpha1.ExposedPort {
	off := false
	return []poseidonv1alpha1.ExposedPort{{Name: "recording", Port: 8930, SSO: &off}}
}
