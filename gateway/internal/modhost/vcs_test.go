package modhost

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

type prListener struct {
	mu    sync.Mutex
	heard []string
}

func (l *prListener) module(id string, paths moduleapi.Paths, fail error) moduleapi.Module {
	return fakeModule{man: manifest(id, paths), provision: func(h moduleapi.Host) error {
		h.VCS().OnPR(func(_ context.Context, ev moduleapi.PREvent) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.heard = append(l.heard, id+":"+ev.Repo)
			return nil
		})
		return fail
	}}
}

func (l *prListener) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.heard)
}

func bootWithVCS(t *testing.T, svc Services, mods ...moduleapi.Module) *Host {
	t.Helper()
	h, err := newListed(Config{Modules: mods, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), svc)
	h.Mount(http.NewServeMux(), Surfaces{
		Dashboard: func(next http.Handler) http.Handler { return next },
		Agent:     func(next http.Handler) http.Handler { return next },
		Core:      []string{"/api/taken"},
	})
	return h
}

func TestModulesHearCoreEventsAfterCoreAndOnlyWhileUp(t *testing.T) {
	bus := vcsbus.New()
	l := &prListener{}
	bus.OnPR(func(context.Context, moduleapi.PREvent) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.heard = append(l.heard, "core")
		return nil
	})
	bootWithVCS(t, Services{VCS: bus},
		l.module("ok", dash("/api/ok"), nil),
		l.module("failed", dash("/api/failed"), errors.New("no")),
		l.module("unmounted", dash("/api/taken"), nil),
	)
	if err := bus.PublishPR(context.Background(), moduleapi.PREvent{Repo: "o/r"}); err != nil {
		t.Fatal(err)
	}
	if got := l.got(); !slices.Equal(got, []string{"core", "ok:o/r"}) {
		t.Fatalf("heard %v, want core first, then only the module that provisioned and mounted", got)
	}
}

func TestModulesReachCoresCluster(t *testing.T) {
	runnerToken := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "sessions", Name: "s-runner"}}
	k8s := k8stest.NewClient(runnerToken)
	cluster := vessel.Cluster{Router: &vessel.Router{K8s: k8s, Namespace: "sessions"}, ControlPlane: "control"}
	var got moduleapi.Host
	mod := fakeModule{man: manifest("kube", dash("/api/kube")), provision: func(h moduleapi.Host) error {
		got = h
		return nil
	}}
	bootWithVCS(t, Services{Cluster: cluster}, mod)
	if got.Cluster().SessionsNamespace() != "sessions" || got.Cluster().ControlPlaneNamespace() != "control" {
		t.Fatalf("host handed %s / %s", got.Cluster().SessionsNamespace(), got.Cluster().ControlPlaneNamespace())
	}
	if err := got.Cluster().Client().Get(context.Background(), client.ObjectKeyFromObject(runnerToken), &corev1.Secret{}); !apierrors.IsForbidden(err) {
		t.Fatalf("a module read a Secret through the cluster client: %v", err)
	}
	logs := moduleapi.PodLogOptions{Container: "composer"}
	if _, err := got.Cluster().PodLogs(context.Background(), "sessions", "env-a", logs); !errors.Is(err, moduleapi.ErrNoPodLogs) {
		t.Fatalf("a cluster without a log reader streamed: %v", err)
	}

	bare := bootWithVCS(t, Services{}, fakeModule{man: manifest("bare", dash("/api/bare")), provision: func(h moduleapi.Host) error {
		got = h
		h.VCS().OnPR(func(context.Context, moduleapi.PREvent) error { return nil })
		return nil
	}})
	if bare.byID["bare"].status() != StatusOK {
		t.Fatal("a host without services failed the module")
	}
	if _, ok, err := got.Cluster().Vessel(context.Background(), "x"); ok || err == nil {
		t.Fatalf("a host without a cluster found a vessel: ok=%v err=%v", ok, err)
	}
	if _, err := got.Cluster().PodLogs(context.Background(), "", "x", moduleapi.PodLogOptions{}); err == nil {
		t.Fatal("a host without a cluster streamed pod logs")
	}
	if err := got.VCS().PublishPR(context.Background(), moduleapi.PREvent{}); err != nil {
		t.Fatalf("publishing without a bus: %v", err)
	}
}

func TestModuleVCSRefusesSubscriptionsAfterSeal(t *testing.T) {
	v := moduleVCS{VCS: noVCS{}, mh: &moduleHost{m: &module{man: manifest("m", dash("/api/m")), sealed: true}}}
	rv := reflect.ValueOf(v)
	iface := reflect.TypeFor[moduleapi.VCS]()
	for method := range iface.Methods() {
		name := method.Name
		if strings.HasPrefix(name, "Publish") {
			continue
		}
		m := rv.MethodByName(name)
		args := make([]reflect.Value, m.Type().NumIn())
		for j := range args {
			args[j] = reflect.Zero(m.Type().In(j))
		}
		panicked := false
		func() {
			defer func() { panicked = recover() != nil }()
			m.Call(args)
		}()
		if !panicked {
			t.Errorf("moduleVCS.%s did not panic on a sealed module", name)
		}
	}
}
