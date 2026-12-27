package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
)

// machineRequest is the body for POST /api/sessions/{id}/machine.
type machineRequest struct {
	Machine string `json:"machine"`
}

// handleSetMachine moves a session to another machine profile and restarts its
// pod there. Only switchable profiles qualify: they share the session disk's
// type, which a GPU node cannot attach.
func (h *sessionsHandler) handleSetMachine(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	var req machineRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	target := machineprofile.Normalize(req.Machine)
	if !h.machines.Known(target) {
		writeJSONError(w, http.StatusBadRequest, "invalid_machine", fmt.Sprintf("unknown or disabled machine %q", req.Machine))
		return
	}
	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	current := machineprofile.Normalize(v.Spec.Machine)
	if !h.machines.CanSwitch(current, target) {
		msg := fmt.Sprintf("a %s session cannot be restarted as %s", current, target)
		if current == target {
			msg = "the session already runs on " + target
		}
		writeJSONError(w, http.StatusBadRequest, "machine_not_switchable", msg)
		return
	}

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var fresh poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, client.ObjectKeyFromObject(v), &fresh); err != nil {
			return err
		}
		patched := fresh.DeepCopy()
		patched.Spec.Machine = target
		return h.k8s.Patch(ctx, patched, client.MergeFromWithOptions(&fresh, client.MergeFromWithOptimisticLock{}))
	})
	if err != nil {
		slog.ErrorContext(ctx, "chat: set machine failed", "name", name, "machine", target, "error", err)
		http.Error(w, "failed to set machine", http.StatusInternalServerError)
		return
	}
	h.repin(ctx, v)
	if err := h.router.RequestRestart(ctx, name); err != nil {
		slog.ErrorContext(ctx, "chat: restart after machine change failed", "name", name, "error", err)
		http.Error(w, "machine changed but the restart failed; restart the session to apply it", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat: machine changed", "name", name, "from", current, "to", target)

	if err := h.k8s.Get(ctx, client.ObjectKeyFromObject(v), v); err != nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(h.crOnlyResponse(ctx, v, h.isPodReady(ctx, v.Status.PodName)))
}
