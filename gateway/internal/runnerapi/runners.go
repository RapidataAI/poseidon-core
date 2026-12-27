package runnerapi

import (
	"context"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// VesselRuns is the slice of vessel.Router a runner's runs go through: the vessel, its
// dispatch queue and its run heartbeat (Status.PendingRuns and Status.RunHeartbeat).
type VesselRuns interface {
	VesselByName(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)
	EnqueueRunDispatch(ctx context.Context, name string, runID int64) error
	SetRunHeartbeat(ctx context.Context, name string, at *metav1.Time) error
}

// Runners is core's moduleapi.Runners: a module reaches neither the TokenReview API nor the
// Vessel CR, so both stay here.
type Runners struct {
	Auth    *Authenticator
	Vessels VesselRuns
}

var _ moduleapi.Runners = Runners{}

// Authenticate implements moduleapi.Runners with the runner token alone: a vessel's sidecar names
// its vessel in X-Poseidon-Vessel, a run pod names nothing.
func (r Runners) Authenticate(req *http.Request) (moduleapi.SidecarCaller, error) {
	if req.Header.Get(VesselHeader) == "" {
		pod, err := r.Auth.RunSidecar(req)
		return moduleapi.SidecarCaller{RunPod: pod}, err
	}
	vessel, err := r.Auth.Sidecar(req)
	return moduleapi.SidecarCaller{Vessel: vessel}, err
}

// Enabled implements moduleapi.Runners from spec.runnerEnabled.
func (r Runners) Enabled(ctx context.Context, vessel string) (bool, error) {
	v, err := r.Vessels.VesselByName(ctxutil.WithoutValues(ctx), vessel)
	if err != nil || v == nil {
		return false, err
	}
	return v.Spec.RunnerEnabled, nil
}

// Dispatch implements moduleapi.Runners.
func (r Runners) Dispatch(ctx context.Context, vessel string, runID int64) error {
	return r.Vessels.EnqueueRunDispatch(ctxutil.WithoutValues(ctx), vessel, runID)
}

// Heartbeat implements moduleapi.Runners.
func (r Runners) Heartbeat(ctx context.Context, vessel string, at *time.Time) error {
	var stamp *metav1.Time
	if at != nil {
		t := metav1.NewTime(*at)
		stamp = &t
	}
	return r.Vessels.SetRunHeartbeat(ctxutil.WithoutValues(ctx), vessel, stamp)
}
