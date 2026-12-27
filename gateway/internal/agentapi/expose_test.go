package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// devStack is a deployment's helm vessel.exposedPorts beside the platform's own.
var devStack = []poseidonv1alpha1.ExposedPort{{Name: "app", Port: 3001}}

func vesExposed(ports ...poseidonv1alpha1.ExposedPort) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-abc", Namespace: "poseidon", UID: "uid-abc"},
		Spec:       poseidonv1alpha1.VesselSpec{ExposedPorts: ports},
		Status:     poseidonv1alpha1.VesselStatus{AuthTokenSecret: "session-abc-auth"},
	}
}

func serveExpose(t *testing.T, h *testHarness, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := &ExposeHandler{Router: h.router, BaseDomain: "poseidon.example", TCP: TCPPool{Host: "tcp.example", First: 20000, Last: 20001},
		Lock: func(ctx context.Context, _ string, fn func(context.Context) error) error { return fn(ctx) }}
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

	got := exposedPorts(t, h.client)
	if _, ok := got["mock"]; ok || got["app"] != 41999 || got["recording"] != 8930 || len(got) != 2 {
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
		{"full, over tcp", http.MethodPost, "/agent/expose", `{"name":"one-more","port":41000,"protocol":"tcp"}`, full, http.StatusConflict},
		{"withdraw platform", http.MethodDelete, "/agent/expose?name=recording", "", nil, http.StatusBadRequest},
		{"withdraw missing", http.MethodDelete, "/agent/expose?name=nope", "", nil, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, vesExposed(tc.ports...), sec("session-abc-auth", "good-token"))
			if w := serveExpose(t, h, tc.method, tc.target, tc.body); w.Code != tc.want {
				t.Fatalf("got %d (%s), want %d", w.Code, strings.TrimSpace(w.Body.String()), tc.want)
			}
			var l unstructured.UnstructuredList
			l.SetGroupVersionKind(tcpRouteGVK.GroupVersion().WithKind("TCPRouteList"))
			if err := h.client.List(t.Context(), &l); err != nil || len(l.Items) != 0 {
				t.Fatalf("a refused call left TCP routes %v (err %v)", l.Items, err)
			}
		})
	}
}

// A TCP exposure's route is its port reservation: kept across a re-point, given back on withdrawal or when the
// exposure does not land, and never taken from another vessel.
func TestExpose_TCP(t *testing.T) {
	other := vesExposed()
	other.Name, other.UID = "session-other", "uid-other"
	h := newHarness(t, vesExposed(), other, sec("session-abc-auth", "good-token"))
	otherPort, err := tcpPorts{k8s: h.client, pool: TCPPool{First: 20000, Last: 20001}}.reserve(t.Context(), other, "mc", 25565)
	if err != nil {
		t.Fatal(err)
	}
	other.Spec.ExposedPorts = []poseidonv1alpha1.ExposedPort{{Name: "mc", Port: 25565, SSO: new(bool), TCPPort: otherPort}}
	if err := h.client.Update(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	if err := (tcpPorts{k8s: h.client}).settle(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	free := 40001 - otherPort
	// A call that died between reserving and patching left this one behind; the name's next call picks it up.
	if _, err := (tcpPorts{k8s: h.client, pool: TCPPool{First: 20000, Last: 20001}}).reserve(t.Context(), vesExposed(), "mc", 1); err != nil {
		t.Fatal(err)
	}
	routes := func() map[string]int64 {
		t.Helper()
		var l unstructured.UnstructuredList
		l.SetGroupVersionKind(tcpRouteGVK.GroupVersion().WithKind("TCPRouteList"))
		if err := h.client.List(t.Context(), &l); err != nil {
			t.Fatal(err)
		}
		out := map[string]int64{}
		for _, r := range l.Items {
			rules, _, _ := unstructured.NestedSlice(r.Object, "spec", "rules")
			ref := rules[0].(map[string]any)["backendRefs"].([]any)[0].(map[string]any)
			if parents, _, _ := unstructured.NestedSlice(r.Object, "spec", "parentRefs"); len(parents) == 1 {
				out[r.GetName()+" "+ref["name"].(string)] = ref["port"].(int64)
			}
		}
		return out
	}
	held := tcpRouteName(otherPort) + " session-other"
	mine := tcpRouteName(free) + " session-abc"

	for _, step := range []struct {
		name, method, target, body string
		code                       int
		url                        string
		routes                     map[string]int64
	}{
		{"publishes the port it holds", http.MethodPost, "/agent/expose", `{"name":"mc","port":25565,"protocol":"tcp"}`,
			http.StatusOK, fmt.Sprintf("tcp://tcp.example:%d", free), map[string]int64{held: 25565, mine: 25565}},
		{"keeps it on a re-point", http.MethodPost, "/agent/expose", `{"name":"mc","port":25566,"protocol":"tcp"}`,
			http.StatusOK, fmt.Sprintf("tcp://tcp.example:%d", free), map[string]int64{held: 25565, mine: 25566}},
		{"pool full", http.MethodPost, "/agent/expose", `{"name":"db","port":5432,"protocol":"tcp"}`,
			http.StatusConflict, "", map[string]int64{held: 25565, mine: 25566}},
		{"gives it back when the name turns http", http.MethodPost, "/agent/expose", `{"name":"mc","port":25566}`,
			http.StatusOK, "https://mc.session-abc.poseidon.example", map[string]int64{held: 25565}},
		{"takes it again", http.MethodPost, "/agent/expose", `{"name":"mc","port":25565,"protocol":"tcp"}`,
			http.StatusOK, fmt.Sprintf("tcp://tcp.example:%d", free), map[string]int64{held: 25565, mine: 25565}},
		{"gives it back on withdrawal", http.MethodDelete, "/agent/expose?name=mc", "",
			http.StatusOK, "", map[string]int64{held: 25565}},
	} {
		w := serveExpose(t, h, step.method, step.target, step.body)
		var resp ExposeResponse
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if w.Code != step.code || resp.URL != step.url {
			t.Fatalf("%s: %d %s, want %d %q", step.name, w.Code, w.Body, step.code, step.url)
		}
		if got := routes(); !maps.Equal(got, step.routes) {
			t.Fatalf("%s: routes = %v, want %v", step.name, got, step.routes)
		}
	}
}

// No call may report success, or a plain 404, while the unauthenticated route still stands.
func TestExpose_TCPRouteThatWillNotGo(t *testing.T) {
	h := newHarness(t, vesExposed(), sec("session-abc-auth", "good-token"))
	if w := serveExpose(t, h, http.MethodPost, "/agent/expose", `{"name":"db","port":5432,"protocol":"tcp"}`); w.Code != http.StatusOK {
		t.Fatalf("tcp: %d %s", w.Code, w.Body)
	}
	broken := false
	h.router.K8s = interceptor.NewClient(h.client.(client.WithWatch), interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if broken {
				return errors.New("apiserver away")
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	for _, step := range []struct {
		method, target, body string
		broken               bool
		want                 int
	}{
		{http.MethodPost, "/agent/expose", `{"name":"db","port":5432}`, true, http.StatusInternalServerError},
		{http.MethodDelete, "/agent/expose?name=db", "", true, http.StatusInternalServerError},
		{http.MethodDelete, "/agent/expose?name=db", "", true, http.StatusInternalServerError},
		{http.MethodPost, "/agent/expose", `{"name":"admin","port":5432}`, true, http.StatusInternalServerError},
		{http.MethodPost, "/agent/expose", `{"name":"admin","port":5432}`, false, http.StatusOK},
	} {
		broken = step.broken
		if w := serveExpose(t, h, step.method, step.target, step.body); w.Code != step.want {
			t.Fatalf("%s %s, route delete broken=%v: %d %s, want %d", step.method, step.body, broken, w.Code, w.Body, step.want)
		}
	}
	if held, err := (tcpPorts{k8s: h.client}).held(t.Context(), "poseidon"); err != nil || len(held) != 0 {
		t.Fatalf("routes left after the retry: %v (err %v)", held, err)
	}
}

// The last free port can be one a failed withdrawal left behind.
func TestExpose_TCPFullPoolTakesBackItsOwn(t *testing.T) {
	h := newHarness(t, vesExposed(), sec("session-abc-auth", "good-token"))
	left := tcpPorts{k8s: h.client, pool: TCPPool{First: 20000, Last: 20001}}
	for _, name := range []string{"old", "older"} {
		if _, err := left.reserve(t.Context(), vesExposed(), name, 5432); err != nil {
			t.Fatal(err)
		}
	}
	if w := serveExpose(t, h, http.MethodPost, "/agent/expose", `{"name":"mc","port":25565,"protocol":"tcp"}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// A replica with TCP off, as during the rollout that turns it on, must not move a name off a route it cannot close.
func TestExpose_TCPOffLeavesTCPNamesAlone(t *testing.T) {
	h := newHarness(t, vesExposed(poseidonv1alpha1.ExposedPort{Name: "db", Port: 5432, SSO: new(bool), TCPPort: 20000}))
	handler := &ExposeHandler{Router: h.router}
	for _, want := range []*poseidonv1alpha1.ExposedPort{nil, {Name: "db", Port: 5432}} {
		if err := handler.patch(t.Context(), vesExposed(), "db", want); !errors.Is(err, errTCPOff) {
			t.Fatalf("patch to %v = %v, want errTCPOff", want, err)
		}
	}
}

// moduleExposures is what a vessel with the browser module mounted was stamped with.
func moduleExposures() []poseidonv1alpha1.ExposedPort {
	off := false
	return []poseidonv1alpha1.ExposedPort{{Name: "recording", Port: 8930, SSO: &off}}
}
