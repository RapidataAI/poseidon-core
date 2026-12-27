package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// Bounds on what POST /api/sessions/{id}/sleep-settings may write. The idle
// range mirrors spec.timeoutMinutes' own schema so the API server can't reject
// a value the dashboard offered. Every warm pin this endpoint writes has an
// end: there is deliberately no way to ask for one without a deadline, because
// a pod nobody has to renew is a pod everybody forgets.
const (
	minIdleTimeoutMinutes = 1
	maxIdleTimeoutMinutes = 1440
	maxExtendHours        = 240
	maxWarmPinHorizon     = 240 * time.Hour
	maxRetainDays         = 90
)

// sleepSettingsRequest is the body for POST /api/sessions/{id}/sleep-settings.
// Every field is optional and omitting one leaves that setting untouched, so the
// dashboard's three controls can POST independently.
type sleepSettingsRequest struct {
	// IdleTimeoutMinutes is the new spec.timeoutMinutes — how long the session
	// may sit idle before the operator sleeps its pod.
	IdleTimeoutMinutes *int32 `json:"idleTimeoutMinutes,omitempty"`
	// ExtendHours pushes the keepWarmUntil deadline out by this many hours,
	// from the current deadline when one is still in the future. 0 cancels the
	// extension.
	ExtendHours *float64 `json:"extendHours,omitempty"`
	// RetainDays keeps the disk this many more days past the retention window. There is no cancel:
	// clearing a lapsed window deletes the vessel, which only DELETE's owner gate may do.
	RetainDays *int `json:"retainDays,omitempty"`
}

// handleSleepSettings configures when a session is allowed to idle-sleep: its
// idle timeout, and a "keep it awake for the next N hours" extension. Both land
// on the Vessel spec, which the operator re-reads every reconcile — so a change
// takes effect within one 60s pass without touching the running pod.
//
// A pin also withholds the pod's safe-to-evict hint, so an extension survives a
// cluster-autoscaler scale-down rather than being parked in Sleeping by one.
func (h *sessionsHandler) handleSleepSettings(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()

	var req sleepSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}

	if _, ok := h.loadChatVessel(ctx, w, name); !ok {
		return
	}

	if req.IdleTimeoutMinutes != nil {
		if *req.IdleTimeoutMinutes < minIdleTimeoutMinutes || *req.IdleTimeoutMinutes > maxIdleTimeoutMinutes {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "idleTimeoutMinutes must be between 1 and 1440")
			return
		}
	}
	if req.ExtendHours != nil {
		if *req.ExtendHours < 0 || *req.ExtendHours > maxExtendHours {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "extendHours must be between 0 and 240")
			return
		}
	}
	if req.RetainDays != nil {
		if *req.RetainDays < 1 || *req.RetainDays > maxRetainDays {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "retainDays must be between 1 and 90")
			return
		}
	}

	now := time.Now()
	key := client.ObjectKey{Namespace: h.namespace, Name: name}
	var patched *poseidonv1alpha1.Vessel
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, key, &cur); err != nil {
			return err
		}
		if (req.IdleTimeoutMinutes != nil || (req.ExtendHours != nil && *req.ExtendHours > 0)) && vesselspec.ReassignBlocked(&cur) {
			return vessel.ErrCredentialsRequired
		}
		next := cur.DeepCopy()
		if req.IdleTimeoutMinutes != nil {
			next.Spec.TimeoutMinutes = *req.IdleTimeoutMinutes
		}
		if req.ExtendHours != nil {
			next.Spec.KeepWarmUntil = extendDeadline(next.Spec.KeepWarmUntil, time.Duration(*req.ExtendHours*float64(time.Hour)), maxWarmPinHorizon, now)
		}
		if req.RetainDays != nil {
			next.Spec.RetainUntil = extendDeadline(next.Spec.RetainUntil, time.Duration(*req.RetainDays)*24*time.Hour, maxRetainDays*24*time.Hour, now)
		}
		if err := h.k8s.Patch(ctx, next, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		patched = next
		return nil
	}); err != nil {
		if errors.Is(err, vessel.ErrCredentialsRequired) {
			writeJSONError(w, http.StatusConflict, "owner_credentials_required",
				"this session was reassigned; its new owner must claim credentials before changing sleep settings")
			return
		}
		slog.ErrorContext(ctx, "sleep settings: patch failed", "name", name, "error", err)
		http.Error(w, "failed to update sleep settings", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "sleep settings updated", "name", name,
		"idleTimeoutMinutes", patched.Spec.TimeoutMinutes,
		"keepWarmUntil", patched.Spec.KeepWarmUntil,
		"retainUntil", patched.Spec.RetainUntil)

	// Pinning a session that has already slept has nothing to keep running, so
	// the pin only means what it says once the pod is back.
	if h.router != nil && req.ExtendHours != nil && patched.Spec.WarmPinned(now) && patched.Status.Phase == poseidonv1alpha1.VesselPhaseSleeping {
		h.router.TouchActivity(ctx, name)
	}

	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, patched); err != nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(h.crOnlyResponse(ctx, patched, h.isPodReady(ctx, patched.Status.PodName)))
}

// extendDeadline pushes current out by by, from the live deadline when it is still ahead, clamped
// to horizon from now; a zero by clears it.
func extendDeadline(current *metav1.Time, by, horizon time.Duration, now time.Time) *metav1.Time {
	if by == 0 {
		return nil
	}
	from := now
	if current != nil && current.After(now) {
		from = current.Time
	}
	until := from.Add(by)
	if limit := now.Add(horizon); until.After(limit) {
		until = limit
	}
	t := metav1.NewTime(until)
	return &t
}
