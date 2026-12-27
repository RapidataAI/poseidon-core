package web

import (
	"context"
	"net/http"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A dashboard chat's vessel runs the create hooks: the runner comes only from a hook.
func TestCreateSessionRunsTheCreateHooks(t *testing.T) {
	for _, attach := range []bool{false, true} {
		h := newTestHandler(t)
		hooks := &vesselhooks.Hooks{}
		_ = hooks.OnCreate("runs", func(c *moduleapi.VesselCreate) { c.Runner = attach })
		h.router.CreateHooks = hooks
		resp, code, body := doCreateRequest(t, h, `{"prompt":"hello","mode":"cli"}`)
		if code != http.StatusCreated {
			t.Fatalf("status = %d (%s)", code, body)
		}
		var got poseidonv1alpha1.Vessel
		if err := h.k8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: resp.Name}, &got); err != nil {
			t.Fatal(err)
		}
		if got.Spec.RunnerEnabled != attach {
			t.Fatalf("attach=%v: RunnerEnabled = %v", attach, got.Spec.RunnerEnabled)
		}
	}
}
