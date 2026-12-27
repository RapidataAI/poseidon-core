// Package runnerapi is core's half of the write-run runner (moduleapi.Runners): the runner's own
// ServiceAccount token, which the agent's shell has no copy of, and the vessel status a run travels on.
package runnerapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	authenticationv1 "k8s.io/api/authentication/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// VesselHeader is the header the runner sets to name its own vessel, mirroring
// the agent surface.
const VesselHeader = "X-Poseidon-Vessel"

// podNameExtra is the TokenReview extra a pod-bound ServiceAccount token carries its pod's name in.
const podNameExtra = "authentication.kubernetes.io/pod-name"

// Authenticator accepts a bearer only when a TokenReview finds it a live poseidon-runner token of the
// vessel ServiceAccount bound to the pod X-Poseidon-Vessel names, or of the run ServiceAccount bound to
// a run pod. The agent's own tokens never pass.
type Authenticator struct {
	K8s client.Client
	// Namespace is the sessions namespace, where every vessel pod runs.
	Namespace string
}

// Sidecar is the vessel the runner token of its own runner sidecar authenticates.
func (a *Authenticator) Sidecar(r *http.Request) (string, error) {
	vessel := r.Header.Get(VesselHeader)
	if vessel == "" {
		return "", errors.New("missing " + VesselHeader + " header")
	}
	pod, err := a.review(r, runspec.VesselServiceAccount)
	if err != nil {
		return "", err
	}
	if pod != vessel {
		return "", errors.New("token is not bound to that vessel's pod")
	}
	return vessel, nil
}

// RunSidecar is the run pod a run pod's runner token is bound to; the module checks that the run it
// claims recorded that pod.
func (a *Authenticator) RunSidecar(r *http.Request) (string, error) {
	pod, err := a.review(r, runspec.RunServiceAccount)
	if err != nil {
		return "", err
	}
	if _, ok := runspec.RunOfPod(pod); !ok {
		return "", errors.New("token is not bound to a run pod")
	}
	return pod, nil
}

// review is the pod a live poseidon-runner token of serviceAccount in the sessions namespace is bound to.
func (a *Authenticator) review(r *http.Request, serviceAccount string) (string, error) {
	auth := r.Header.Get("Authorization")
	const bearerPrefix = "Bearer "
	if !strings.HasPrefix(auth, bearerPrefix) {
		return "", errors.New("missing or malformed Authorization header")
	}
	presented := strings.TrimSpace(auth[len(bearerPrefix):])
	if presented == "" {
		return "", errors.New("empty bearer token")
	}

	review := &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{
		Token: presented, Audiences: []string{runspec.RunnerTokenAudience},
	}}
	if err := a.K8s.Create(ctxutil.WithoutValues(r.Context()), review); err != nil {
		slog.WarnContext(r.Context(), "runner token review failed", "vessel", r.Header.Get(VesselHeader), "err", err)
		return "", fmt.Errorf("token review failed: %w", moduleapi.ErrSidecarAuthUnavailable)
	}
	st := review.Status
	pods := st.User.Extra[podNameExtra]
	switch {
	case !st.Authenticated:
		return "", errors.New("invalid token")
	case !slices.Contains(st.Audiences, runspec.RunnerTokenAudience):
		return "", errors.New("token is not for the runner")
	case st.User.Username != "system:serviceaccount:"+a.Namespace+":"+serviceAccount:
		return "", errors.New("token is not a " + serviceAccount + " token")
	case len(pods) != 1 || pods[0] == "":
		return "", errors.New("token is not bound to a pod")
	}
	return pods[0], nil
}
