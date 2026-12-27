package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

var errVesselBusy = errors.New("session is busy")

// sessionActions owns the core verbs on /api/sessions/{id}: reassign, credentials, workstate
// and the dismissals. They act on any session, on the board or not.
type sessionActions struct {
	*deps
}

// reassignRequest is the body for POST /api/sessions/{id}/reassign: the users.id of the new owner.
type reassignRequest struct {
	UserID string `json:"userId"`
}

// handleReassign moves a session to a new owner so it leaves the current
// owner's board and surfaces under the target's "only my sessions" view. Owner
// fields live on the Vessel spec (the operator only ever writes status), so a
// plain merge patch is durable.
//
// With the DB enabled it also re-points the vessel row's identity, and moves the vessels under its chat.
func (h *sessionActions) handleReassign(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	var req reassignRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.UserID) == "" {
		writeJSONError(w, http.StatusBadRequest, "missing_user", "the new owner's userId is required to reassign a session")
		return
	}

	// Poseidon-level RBAC: reassignment hands work (and, in 5b, execution
	// identity) to someone else, so it is gated on the caller's roles.
	if !h.rbacAllowed(ctx, moduleapi.CapAssign) {
		writeJSONError(w, http.StatusForbidden, "forbidden", "your account is not permitted to reassign a session")
		return
	}

	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		slog.ErrorContext(ctx, "reassign: failed to get session", "name", name, "error", err)
		http.Error(w, "failed to get session", http.StatusInternalServerError)
		return
	}
	if !grantFrom(ctx).Manages() {
		writeJSONError(w, http.StatusForbidden, "forbidden", "only the session's owner can reassign it")
		return
	}
	to, found, err := h.chatStore.UserByID(ctx, req.UserID)
	if err != nil {
		slog.ErrorContext(ctx, "reassign: failed to read the new owner", "name", name, "error", err)
		http.Error(w, "failed to read the new owner", http.StatusInternalServerError)
		return
	}
	if !found {
		writeJSONError(w, http.StatusBadRequest, "unknown_user", "no such person to reassign the session to")
		return
	}

	ownerChanged := v.Spec.OwnerID != to.ID
	if ownerChanged && vesselspec.BusyForReassign(&v, time.Now()) {
		writeJSONError(w, http.StatusConflict, "session_busy",
			"stop the active turn or wait for queued work to finish before reassigning this session")
		return
	}
	children := h.childVessels(ctx, v.Name)
	if ownerChanged {
		for _, child := range children {
			var cv poseidonv1alpha1.Vessel
			if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: child}, &cv); err != nil {
				continue
			}
			if cv.Spec.OwnerID != v.Spec.OwnerID {
				continue
			}
			if vesselspec.BusyForReassign(&cv, time.Now()) {
				writeJSONError(w, http.StatusConflict, "session_busy",
					"child session "+child+" is busy; wait for it to finish before reassigning")
				return
			}
		}
	}
	patched, err := h.reassignVessel(ctx, &v, to)
	if errors.Is(err, errVesselBusy) {
		writeJSONError(w, http.StatusConflict, "session_busy",
			"stop the active turn or wait for queued work to finish before reassigning this session")
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "failed to reassign session", "name", name, "to", to.ID, "error", err)
		http.Error(w, "failed to reassign session", http.StatusInternalServerError)
		return
	}
	h.reassignChildren(ctx, children, v.Spec.OwnerID, to)

	slog.InfoContext(ctx, "reassigned session", "name", name, "from", v.Spec.OwnerID, "to", to.ID)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, patched))
}

// reassignVessel moves one vessel, its work record and its dashboard chat to to.
// When the owner changes it strips the previous owner's per-user credential, revokes
// the running pod's bearer token and PodKeys cache, and backdates LastActivityTime so
// the operator idle-sleeps the pod without crashing it.
func (h *sessionActions) reassignVessel(ctx context.Context, v *poseidonv1alpha1.Vessel, to moduleapi.Person) (*poseidonv1alpha1.Vessel, error) {
	key := client.ObjectKey{Namespace: h.namespace, Name: v.Name}
	var (
		patched        *poseidonv1alpha1.Vessel
		oldTokenSecret string
		didOwnerChange bool
	)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, key, &cur); err != nil {
			return err
		}
		ownerChanged := cur.Spec.OwnerID != to.ID
		if ownerChanged && vesselspec.BusyForReassign(&cur, time.Now()) {
			return errVesselBusy
		}
		next := cur.DeepCopy()
		next.Spec.OwnerID, next.Spec.OwnerEmail, next.Spec.OwnerName = to.ID, to.Email, to.Name
		if ownerChanged {
			kept := make([]poseidonv1alpha1.CredentialRef, 0, len(next.Spec.CredentialRefs))
			for _, cr := range next.Spec.CredentialRefs {
				if usercreds.IsUserSecret(cr.SecretRef) {
					continue
				}
				kept = append(kept, cr)
			}
			next.Spec.CredentialRefs = kept
			next.Spec.KeepWarm = false
			next.Spec.KeepWarmUntil = nil
			if next.Annotations == nil {
				next.Annotations = map[string]string{}
			}
			next.Annotations[vesselspec.NeedsOwnerCredentialAnnotation] = "true"
			if cur.Status.Phase == poseidonv1alpha1.VesselPhaseRunning {
				next.Annotations[vesselspec.CredentialChangedAtAnnotation] = vesselspec.CredentialChangedAtValue(time.Now(), cur.Status.StartTime)
				// Protect from immediate retention deletion after evictForReassign backdates LastActivityTime.
				minRetain := metav1.NewTime(time.Now().Add(24 * time.Hour))
				if next.Spec.RetainUntil == nil || next.Spec.RetainUntil.Before(&minRetain) {
					next.Spec.RetainUntil = &minRetain
				}
			} else {
				delete(next.Annotations, vesselspec.CredentialChangedAtAnnotation)
			}
		}
		if err := h.k8s.Patch(ctx, next, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		patched = next
		oldTokenSecret = cur.Status.AuthTokenSecret
		didOwnerChange = ownerChanged
		return nil
	}); err != nil {
		return nil, err
	}

	if didOwnerChange {
		h.dropPodKey(v.Name)
		if oldTokenSecret != "" {
			sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: oldTokenSecret, Namespace: h.namespace}}
			for attempt := range 3 {
				err := h.k8s.Delete(ctx, sec)
				if err == nil || kerrors.IsNotFound(err) {
					break
				}
				if attempt == 2 {
					slog.WarnContext(ctx, "reassign: delete old auth token secret failed", "vessel", v.Name, "secret", oldTokenSecret, "err", err)
				}
			}
		}
		if err := h.evictForReassign(ctx, v.Name); err != nil {
			slog.WarnContext(ctx, "reassign: backdate activity for idle-sleep failed", "vessel", v.Name, "err", err)
		}
		// Revoke any workload tokens minted for the previous owner (registered via OnStop hooks).
		if h.createHooks != nil {
			h.createHooks.Stopped(ctx, v.Name)
		}
	}

	// Mirror the ownership change onto the product item: ensure the vessel is
	// represented, then move the assignee + append the audit row and re-point the
	// vessel link's execution identity to the new owner.
	h.trackLogged(ctx, v, "board")
	if err := h.items.Reassign(ctx, v.Name, to.ID); err != nil {
		slog.WarnContext(ctx, "reassign: work record reassign failed", "vessel", v.Name, "err", err)
	}

	// The chat moves to the new owner and stays in the previous one's sidebar as a chat they can edit.
	// Best-effort: the reassignment has already succeeded on the Vessel.
	if _, err := h.chatStore.ReassignChatByVessel(ctx, v.Name, to.ID); err != nil {
		slog.WarnContext(ctx, "reassign: chat ownership transfer failed", "vessel", v.Name, "err", err)
	}

	return patched, nil
}

// evictForReassign clears busy/run state and backdates LastActivityTime past the idle timeout
// so the operator sleeps the old pod cleanly instead of crashing it on missing credentials.
func (h *sessionActions) evictForReassign(ctx context.Context, name string) error {
	key := client.ObjectKey{Namespace: h.namespace, Name: name}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, key, &cur); err != nil {
			if kerrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		if cur.Status.Phase != poseidonv1alpha1.VesselPhaseRunning {
			// Cancel any in-flight wake signal on a Sleeping/Failed vessel without moving older timestamps.
			if cur.Status.LastActivityTime == nil || time.Since(cur.Status.LastActivityTime.Time) >= 5*time.Minute {
				return nil
			}
			base := cur.DeepCopy()
			backdated := metav1.NewTime(time.Now().Add(-5 * time.Minute))
			cur.Status.LastActivityTime = &backdated
			return h.k8s.Status().Patch(ctx, &cur, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		}
		base := cur.DeepCopy()
		now := metav1.Now()
		cur.Status.ClearBusyActivity(now)
		cur.Status.RunHeartbeat = nil
		timeout := max(int(cur.Spec.TimeoutMinutes), 1)
		backdated := metav1.NewTime(time.Now().Add(-time.Duration(timeout+5) * time.Minute))
		cur.Status.LastActivityTime = &backdated
		return h.k8s.Status().Patch(ctx, &cur, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
	})
}

// childVessels lists the vessels under root's chat; read it before the root's chat changes author.
func (h *sessionActions) childVessels(ctx context.Context, root string) []string {
	children, err := h.chatStore.DescendantVessels(ctx, root)
	if err != nil {
		slog.WarnContext(ctx, "reassign: list child vessels failed", "vessel", root, "err", err)
	}
	return children
}

// reassignChildren hands the child vessels to to as well, leaving any someone other than fromID owns.
// Best-effort: the root has already moved.
func (h *sessionActions) reassignChildren(ctx context.Context, children []string, fromID string, to moduleapi.Person) {
	for _, child := range children {
		var cv poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: child}, &cv); err != nil {
			if !kerrors.IsNotFound(err) {
				slog.WarnContext(ctx, "reassign: get child vessel failed", "vessel", child, "err", err)
			}
			if _, err := h.chatStore.ReassignChatByVessel(ctx, child, to.ID); err != nil {
				slog.WarnContext(ctx, "reassign: child chat transfer failed", "vessel", child, "err", err)
			}
			continue
		}
		if cv.Spec.OwnerID != fromID {
			continue
		}
		if _, err := h.reassignVessel(ctx, &cv, to); err != nil {
			slog.WarnContext(ctx, "reassign: child vessel failed", "vessel", child, "err", err)
		}
	}
}

// restartVessel recreates a running vessel's pod off its PVC, so a swapped
// credential (env read only at container start) takes effect now. A sleeping
// vessel is left asleep: its next open mounts the new credential anyway.
func (h *sessionActions) restartVessel(ctx context.Context, v *poseidonv1alpha1.Vessel) error {
	if v.Status.Phase == poseidonv1alpha1.VesselPhaseSleeping {
		return nil
	}
	base := v.DeepCopy()
	patched := v.DeepCopy()
	vessel.MarkRestart(patched, metav1.Now())
	return h.k8s.Status().Patch(ctx, patched, client.MergeFrom(base))
}

// workStateRequest is the body for POST /api/sessions/{id}/workstate.
type workStateRequest struct {
	WorkState string `json:"workState"`
}

// manuallyAssignableWorkState validates a work state a human picked: the full work-state enum.
func manuallyAssignableWorkState(s string) (moduleapi.WorkState, bool) {
	switch moduleapi.WorkState(s) {
	case moduleapi.WorkTodo,
		moduleapi.WorkBuilding,
		moduleapi.WorkReview,
		moduleapi.WorkDone:
		return moduleapi.WorkState(s), true
	default:
		return "", false
	}
}

// handleSetWorkState overrides a session's work state in Postgres and refolds ancestor cards
// via SetDerivedWorkState without waking conductor pods.
func (h *sessionActions) handleSetWorkState(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if !h.rbacAllowed(ctx, moduleapi.CapSpawnVessel) {
		writeJSONError(w, http.StatusForbidden, "forbidden", "your account is not permitted to update work state")
		return
	}

	var req workStateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	ws, ok := manuallyAssignableWorkState(strings.TrimSpace(req.WorkState))
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid_work_state",
			"workState must be one of todo, building, review, done")
		return
	}

	existing, err := h.items.WorkStateByVessel(ctx, name)
	if err != nil {
		slog.ErrorContext(ctx, "set workstate: read work record failed", "name", name, "error", err)
		http.Error(w, "failed to set session state", http.StatusInternalServerError)
		return
	}

	// Work-state lives in Postgres and outlives the Vessel CR, which retention
	// deletes 7 days after a session's last activity. A long-idle chat still shows
	// on the board / sidebar Active section from its durable work record after its
	// CR is gone, so completing it must not require the live CR. With the CR
	// present we (re-)mirror it — lazily giving an un-mirrored ad-hoc session a
	// product item to write to; with it reaped we update the existing record.
	var v poseidonv1alpha1.Vessel
	getErr := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, &v)
	live := getErr == nil
	switch {
	case live:
		h.trackLogged(ctx, &v, "board")
	case kerrors.IsNotFound(getErr):
		if existing == "" {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
	default:
		slog.ErrorContext(ctx, "set workstate: failed to get session", "name", name, "error", getErr)
		http.Error(w, "failed to get session", http.StatusInternalServerError)
		return
	}

	if _, err := h.items.MoveWorkState(ctx, name, string(ws), true); err != nil {
		slog.ErrorContext(ctx, "failed to set session work-state", "name", name, "to", ws, "error", err)
		http.Error(w, "failed to set session state", http.StatusInternalServerError)
		return
	}

	slog.InfoContext(ctx, "set session work-state", "name", name, "to", ws)
	w.Header().Set("Content-Type", "application/json")
	if live {
		json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, &v))
	} else {
		json.NewEncoder(w).Encode(h.sessionResponseFromRecord(ctx, name))
	}
}
