package modhost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/hostroute"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func hostModule(id, host string, fail bool) fakeModule {
	return fakeModule{man: manifest(id, moduleapi.Paths{}), provision: func(h moduleapi.Host) error {
		h.Hosts().Host(host, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, id) }))
		if fail {
			return errors.New("boom")
		}
		return nil
	}}
}

// A provisioned module serves its host; a failed one's route is withdrawn; a host the
// gateway answers itself fails the module.
func TestModuleHostRoutes(t *testing.T) {
	routes := &hostroute.Routes{Own: []string{"poseidon.example"}}
	h, err := newListed(Config{Modules: []moduleapi.Module{
		hostModule("dumpx", "dump.example.com", false),
		hostModule("broken", "broken.example.com", true),
		hostModule("greedy", "poseidon.example", false),
	}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Hosts: routes})
	served := routes.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "mux") }))
	for host, want := range map[string]string{"dump.example.com": "dumpx", "broken.example.com": "mux", "poseidon.example": "mux"} {
		r := httptest.NewRequest(http.MethodGet, "http://"+host+"/x", nil)
		w := httptest.NewRecorder()
		served.ServeHTTP(w, r)
		if w.Body.String() != want {
			t.Errorf("%s = %q, want %q", host, w.Body, want)
		}
	}
	if h.byID["greedy"].status() != StatusFailed || h.byID["dumpx"].status() != StatusOK {
		t.Fatalf("statuses: greedy %s, dumpx %s", h.byID["greedy"].status(), h.byID["dumpx"].status())
	}
}

// Identity knows a vessel by its agent token alone and a person only with sign-in on.
func TestIdentity(t *testing.T) {
	v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-x", Namespace: "poseidon"},
		Spec:   poseidonv1alpha1.VesselSpec{OwnerEmail: "ana@example.com", OwnerName: "Ana"},
		Status: poseidonv1alpha1.VesselStatus{AuthTokenSecret: "session-x-auth"}}
	tok := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "session-x-auth", Namespace: "poseidon"},
		Data: map[string][]byte{"token": []byte("agent-token")}}
	c := k8stest.NewClient(v, tok)
	id := Identity{Agents: &agentapi.Authenticator{K8s: c, Namespace: "poseidon"}}
	req := func(token string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/x", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set(agentapi.VesselHeader, "session-x")
		return r
	}
	got, ok := id.BearerVessel(req("agent-token"))
	if !ok || got != (moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "session-x", VesselOwnerEmail: "ana@example.com", VesselOwnerName: "Ana"}) {
		t.Fatalf("BearerVessel = %+v %v", got, ok)
	}
	if _, ok := id.BearerVessel(req("runner-token")); ok {
		t.Fatal("a wrong token named a vessel")
	}
	if id.SignInRequired() {
		t.Fatal("no session handler must mean no sign-in")
	}
	if _, ok := id.SessionUser(req("agent-token")); ok {
		t.Fatal("a person signed in without a session handler")
	}
	if !(Identity{Sessions: &auth.Handler{}}).SignInRequired() {
		t.Fatal("a session handler must mean sign-in")
	}
	var mod moduleapi.Host
	m := fakeModule{man: manifest("idx", moduleapi.Paths{}), provision: func(h moduleapi.Host) error { mod = h; return nil }}
	host, _ := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet})
	host.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	if !mod.Identity().SignInRequired() {
		t.Fatal("an unconfigured identity must fail closed with SignInRequired=true")
	}
	if _, ok := mod.Identity().BearerVessel(req("agent-token")); ok {
		t.Fatal("an unconfigured identity named a vessel")
	}
	// SigningKey isolates modules from core-reserved purposes and sibling modules.
	var modA, modB moduleapi.Host
	keySpy := spyIdentity{}
	ma := fakeModule{man: manifest("alpha", moduleapi.Paths{}), provision: func(h moduleapi.Host) error { modA = h; return nil }}
	mb := fakeModule{man: manifest("beta", moduleapi.Paths{}), provision: func(h moduleapi.Host) error { modB = h; return nil }}
	h2, _ := newListed(Config{Modules: []moduleapi.Module{ma, mb}, Log: quiet})
	h2.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Identity: keySpy})
	if modA.Identity().SigningKey("wake auth") != nil || modA.Identity().SigningKey("session refresh token") != nil {
		t.Fatal("module obtained a core-reserved signing key")
	}
	if string(modA.Identity().SigningKey("grant")) == string(modB.Identity().SigningKey("grant")) {
		t.Fatal("two modules derived the same signing key for the same generic purpose")
	}
	if string(modA.Identity().SigningKey("alpha read grant")) != "alpha read grant" {
		t.Fatal("module-prefixed purpose broke legacy derivation")
	}
}

type spyIdentity struct{}

func (spyIdentity) SignInRequired() bool { return true }
func (spyIdentity) SessionUser(*http.Request) (moduleapi.Viewer, bool) {
	return moduleapi.Viewer{}, false
}
func (spyIdentity) BearerVessel(*http.Request) (moduleapi.Viewer, bool) {
	return moduleapi.Viewer{}, false
}
func (spyIdentity) SigningKey(purpose string) []byte { return []byte(purpose) }

type spyInbound struct{ noInbound }

func (spyInbound) Open(_ context.Context, origin chatsession.Origin, _ moduleapi.Person) (moduleapi.InboundChat, error) {
	return moduleapi.InboundChat{Origin: origin, Vessel: "v-1"}, nil
}
func (spyInbound) Record(context.Context, moduleapi.InboundChat, string, []moduleapi.PromptFile) error {
	return nil
}
func (spyInbound) Deliver(_ context.Context, chat moduleapi.InboundChat, _ string, _ []moduleapi.PromptFile) (string, error) {
	return chat.Vessel, nil
}

type noopChannel struct{}

func (noopChannel) Reply(context.Context, moduleapi.ChannelChat, string) error  { return nil }
func (noopChannel) Notify(context.Context, moduleapi.ChannelChat, string) error { return nil }
func (noopChannel) Link(moduleapi.ChannelChat) string                           { return "" }
func (noopChannel) AcceptsDashboard(_ context.Context, chats []moduleapi.ChannelChat) ([]bool, error) {
	return make([]bool, len(chats)), nil
}

func TestModuleInboundIsolation(t *testing.T) {
	ch := extpoints.NewChannels()
	if err := ch.Claim("slack", "slack", noopChannel{}); err != nil {
		t.Fatal(err)
	}
	in := moduleInbound{id: "email", inner: spyInbound{}, channels: ch}
	ctx := context.Background()
	ada := moduleapi.Person{Email: "ada@example.com", Name: "Ada"}
	for _, src := range []string{moduleapi.DashboardSource, "slack"} {
		origin := chatsession.Origin{Source: src, Key: "k1"}
		chat := moduleapi.InboundChat{Origin: origin, Vessel: "v-1"}
		if _, err := in.Open(ctx, origin, ada); err == nil {
			t.Errorf("Open(%q) allowed, want refusal", src)
		}
		if err := in.Record(ctx, chat, "hi", nil); err == nil {
			t.Errorf("Record(%q) allowed, want refusal", src)
		}
		if _, err := in.Deliver(ctx, chat, "hi", nil); err == nil {
			t.Errorf("Deliver(%q) allowed, want refusal", src)
		}
	}
	own := chatsession.Origin{Source: "email", Key: "m1"}
	chat, err := in.Open(ctx, own, ada)
	if err != nil {
		t.Fatalf("Open(own) = %v", err)
	}
	if err := in.Record(ctx, chat, "hi", nil); err != nil {
		t.Fatalf("Record(own) = %v", err)
	}
	if _, err := in.Deliver(ctx, chat, "hi", nil); err != nil {
		t.Fatalf("Deliver(own) = %v", err)
	}
}
