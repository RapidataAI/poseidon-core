package run

import (
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestBuildScheme(t *testing.T) {
	kind := schema.GroupVersionKind{Group: "example.org", Version: "v1", Kind: "Weather"}
	calls := 0
	add := func(s *runtime.Scheme) error {
		calls++
		s.AddKnownTypeWithName(kind, &runtime.Unknown{})
		return nil
	}
	s, err := buildScheme(Options{KubeTypes: []func(*runtime.Scheme) error{add}})
	if err != nil || calls != 1 || !s.Recognizes(kind) {
		t.Fatalf("registration calls=%d err=%v", calls, err)
	}
	plain, err := buildScheme(Options{})
	if err != nil || plain.Recognizes(kind) {
		t.Fatalf("unexpected deployment registration in default scheme: %v", err)
	}
	failed := errors.New("registration failed")
	fail := func(*runtime.Scheme) error { return failed }
	if s, err := buildScheme(Options{KubeTypes: []func(*runtime.Scheme) error{fail, add}}); s != nil || !errors.Is(err, failed) || calls != 1 {
		t.Fatalf("continued after failed registration: calls=%d err=%v", calls, err)
	}
}
