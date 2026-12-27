package vessel

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func TestRouterBlocksWakesAndQueuesWhenReassignBlocked(t *testing.T) {
	ctx := context.Background()
	started := metav1.NewTime(time.Now().Add(-time.Minute).UTC().Truncate(time.Second))
	staleStamp := vesselspec.CredentialChangedAtValue(time.Now(), &started)

	cases := []struct {
		name         string
		phase        poseidonv1alpha1.VesselPhase
		annotations  map[string]string
		allowRestart bool
	}{
		{
			name:        "needs owner credential",
			phase:       poseidonv1alpha1.VesselPhaseSleeping,
			annotations: map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"},
		},
		{
			name:         "stale running pod",
			phase:        poseidonv1alpha1.VesselPhaseRunning,
			annotations:  map[string]string{vesselspec.CredentialChangedAtAnnotation: staleStamp},
			allowRestart: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "v1", Namespace: "poseidon", Annotations: tc.annotations},
				Spec:       poseidonv1alpha1.VesselSpec{OwnerID: person("bob@example.com").ID, OwnerEmail: "bob@example.com"},
				Status:     poseidonv1alpha1.VesselStatus{Phase: tc.phase, StartTime: &started},
			}
			cl := k8stest.NewBuilder(v).WithStatusSubresource(v).Build()
			r := &Router{DefaultHarness: agentstest.Harness, K8s: cl, Namespace: "poseidon"}

			r.TouchActivity(ctx, "v1")
			var after poseidonv1alpha1.Vessel
			if err := cl.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "v1"}, &after); err != nil {
				t.Fatalf("get: %v", err)
			}
			if after.Status.LastActivityTime != nil {
				t.Fatalf("TouchActivity stamped LastActivityTime on blocked vessel")
			}

			for op, fn := range map[string]func() error{
				"EnsureForChat": func() error {
					_, _, err := r.EnsureForChat(ctx, "v1", chatsession.Origin{}, "hi", nil, poseidonv1alpha1.VesselAgentModeBuild, person("bob@example.com"))
					return err
				},
				"EnqueuePrompt":      func() error { return r.EnqueuePrompt(ctx, "v1", "hi", "web") },
				"InterruptChat":      func() error { return r.InterruptChat(ctx, "v1", "own") },
				"ApproveChatPlan":    func() error { return r.ApproveChatPlan(ctx, "v1", "own") },
				"SelectChatOption":   func() error { return r.SelectChatOption(ctx, "v1", "own", 0) },
				"CompactChat":        func() error { return r.CompactChat(ctx, "v1", "own") },
				"RetitleChat":        func() error { return r.RetitleChat(ctx, "v1", "own", "digest") },
				"EnqueueRunDispatch": func() error { return r.EnqueueRunDispatch(ctx, "v1", 7) },
			} {
				if err := fn(); !errors.Is(err, ErrCredentialsRequired) {
					t.Errorf("%s err = %v, want ErrCredentialsRequired", op, err)
				}
			}

			err := r.RequestRestart(ctx, "v1")
			if tc.allowRestart && err != nil {
				t.Errorf("RequestRestart on stale running vessel err = %v, want nil", err)
			}
			if !tc.allowRestart && !errors.Is(err, ErrCredentialsRequired) {
				t.Errorf("RequestRestart on needs-owner vessel err = %v, want ErrCredentialsRequired", err)
			}
		})
	}
}
