package agentapi

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// maxResizeGi is the hard cap on self-service volume growth, mirroring the
// operator's maxStorageSize. The operator clamps anyway, but rejecting here
// gives the agent a clear error instead of a silently-clamped request.
const maxResizeGi = 50

// ResizeHandler lets an agent grow its own session PVC on demand. It patches
// the caller's own Vessel spec.storage.size; the operator's ensurePVC performs
// the actual online expansion on its next reconcile. Growth only — the request
// is rejected if it would not increase the volume, and the size is capped at
// maxResizeGi.
type ResizeHandler struct {
	Router *vessel.Router
}

// ResizeRequest is the JSON body: the desired total size in GiB.
type ResizeRequest struct {
	SizeGi int `json:"size_gi"`
}

// ResizeResponse reports the transition and the cap so the agent can see what
// it asked for landed and how much headroom remains.
type ResizeResponse struct {
	OldSizeGi int `json:"old_size_gi"`
	NewSizeGi int `json:"new_size_gi"`
	MaxSizeGi int `json:"max_size_gi"`
}

// Resize states GET /agent/resize reports. Retrying means the CSI resizer parked a refused
// expansion and retries on its own five-minute timer; Detail carries the cloud's reason.
const (
	ResizeDone     = "done"
	ResizePending  = "pending"
	ResizeResizing = "resizing"
	ResizeRetrying = "retrying"
)

// ResizeStatus is the GET answer: what the vessel asked for against what the volume has.
type ResizeStatus struct {
	RequestedGi int        `json:"requested_gi"`
	CapacityGi  int        `json:"capacity_gi"`
	MaxSizeGi   int        `json:"max_size_gi"`
	State       string     `json:"state"`
	Detail      string     `json:"detail,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
}

// HandleResize implements /agent/resize for the authenticated vessel only: POST grows its PVC,
// GET reports how far the growth has got.
func (h *ResizeHandler) HandleResize(w http.ResponseWriter, r *http.Request) {
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.status(w, r, v)
		return
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req ResizeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}

	if req.SizeGi <= 0 {
		http.Error(w, "size_gi must be a positive integer", http.StatusBadRequest)
		return
	}
	if req.SizeGi > maxResizeGi {
		http.Error(w, fmt.Sprintf("size_gi %d exceeds the %dGi cap", req.SizeGi, maxResizeGi), http.StatusBadRequest)
		return
	}

	current := currentSizeGi(v)
	if req.SizeGi <= current {
		http.Error(w, fmt.Sprintf("size_gi %d must be greater than the current %dGi (volumes cannot shrink)", req.SizeGi, current), http.StatusBadRequest)
		return
	}

	// Patch the caller's own spec.storage.size; the operator expands the PVC
	// on its next reconcile.
	patched := v.DeepCopy()
	if patched.Spec.Storage == nil {
		patched.Spec.Storage = &poseidonv1alpha1.VesselStorage{}
	}
	patched.Spec.Storage.Size = fmt.Sprintf("%dGi", req.SizeGi)

	if err := h.Router.K8s.Patch(r.Context(), patched, client.MergeFrom(v)); err != nil {
		slog.WarnContext(r.Context(), "resize: patch vessel failed", "vessel", v.Name, "err", err)
		http.Error(w, "failed to apply resize", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ResizeResponse{
		OldSizeGi: current,
		NewSizeGi: req.SizeGi,
		MaxSizeGi: maxResizeGi,
	})
}

func (h *ResizeHandler) status(w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel) {
	name := v.Status.PVCName
	if name == "" {
		name = v.Name + "-data"
	}
	var pvc corev1.PersistentVolumeClaim
	if err := h.Router.K8s.Get(r.Context(), client.ObjectKey{Namespace: v.Namespace, Name: name}, &pvc); err != nil {
		if apierrors.IsNotFound(err) {
			http.Error(w, "this vessel has no session disk", http.StatusNotFound)
			return
		}
		slog.WarnContext(r.Context(), "resize: get pvc failed", "vessel", v.Name, "err", err)
		http.Error(w, "failed to read the session disk", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, resizeStatus(currentSizeGi(v), &pvc))
}

// resizeStatus compares the Vessel's requested size with the PVC's request, capacity and
// resize conditions; ControllerResizeError carries the cloud's refusal verbatim.
func resizeStatus(requestedGi int, pvc *corev1.PersistentVolumeClaim) ResizeStatus {
	capacity := pvc.Status.Capacity[corev1.ResourceStorage]
	st := ResizeStatus{RequestedGi: requestedGi, CapacityGi: toGi(capacity), MaxSizeGi: maxResizeGi}
	var cond *corev1.PersistentVolumeClaimCondition
	for i := range pvc.Status.Conditions {
		c := &pvc.Status.Conditions[i]
		if c.Status != corev1.ConditionTrue {
			continue
		}
		if cond == nil || c.Type == corev1.PersistentVolumeClaimControllerResizeError || c.Type == corev1.PersistentVolumeClaimNodeResizeError {
			cond = c
		}
	}
	request := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	switch {
	case st.CapacityGi >= requestedGi && cond == nil:
		st.State = ResizeDone
	case toGi(request) < requestedGi:
		st.State = ResizePending
		st.Detail = "the operator has not passed the new size to the volume yet"
	case cond != nil && (cond.Type == corev1.PersistentVolumeClaimControllerResizeError || cond.Type == corev1.PersistentVolumeClaimNodeResizeError):
		st.State = ResizeRetrying
	default:
		st.State = ResizeResizing
	}
	if cond != nil && st.State != ResizePending {
		st.Detail = cond.Message
		if st.Detail == "" {
			st.Detail = string(cond.Type)
		}
		if !cond.LastTransitionTime.IsZero() {
			t := cond.LastTransitionTime.UTC()
			st.Since = &t
		}
	}
	return st
}

func toGi(q resource.Quantity) int {
	return int(q.Value() / (1 << 30))
}

// currentSizeGi reports the vessel's current requested size in whole GiB,
// rounding down. An unset or unparseable size resolves to the default.
func currentSizeGi(v *poseidonv1alpha1.Vessel) int {
	size := vesselspec.DefaultStorageSize
	if v.Spec.Storage != nil && v.Spec.Storage.Size != "" {
		size = v.Spec.Storage.Size
	}
	q, err := resource.ParseQuantity(size)
	if err != nil {
		q = resource.MustParse(vesselspec.DefaultStorageSize)
	}
	return toGi(q)
}
