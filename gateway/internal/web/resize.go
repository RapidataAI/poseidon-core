package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

const maxWebResizeGi = 50

// resizeDiskRequest is the body for POST /api/sessions/{id}/resize.
type resizeDiskRequest struct {
	SizeGi int `json:"sizeGi"`
}

// vesselStorageSizeGi resolves the vessel's requested PVC size in whole GiB.
func vesselStorageSizeGi(v *poseidonv1alpha1.Vessel) int {
	size := vesselspec.DefaultStorageSize
	if v.Spec.Storage != nil && v.Spec.Storage.Size != "" {
		size = v.Spec.Storage.Size
	}
	q, err := resource.ParseQuantity(size)
	if err != nil {
		q = resource.MustParse(vesselspec.DefaultStorageSize)
	}
	return int(q.Value() / (1 << 30))
}

// handleResizeDisk grows a vessel's session PVC (works even when Sleeping or Failed).
func (h *sessionsHandler) handleResizeDisk(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	var req resizeDiskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.SizeGi <= 0 || req.SizeGi > maxWebResizeGi {
		writeJSONError(w, http.StatusBadRequest, "invalid_size", fmt.Sprintf("sizeGi must be between 1 and %d", maxWebResizeGi))
		return
	}
	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	current := vesselStorageSizeGi(v)
	if req.SizeGi <= current {
		writeJSONError(w, http.StatusBadRequest, "invalid_size", fmt.Sprintf("sizeGi %d must be greater than current %dGi", req.SizeGi, current))
		return
	}

	var updated poseidonv1alpha1.Vessel
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var fresh poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, client.ObjectKeyFromObject(v), &fresh); err != nil {
			return err
		}
		if cur := vesselStorageSizeGi(&fresh); req.SizeGi <= cur {
			updated = fresh
			return nil
		}
		patched := fresh.DeepCopy()
		if patched.Spec.Storage == nil {
			patched.Spec.Storage = &poseidonv1alpha1.VesselStorage{}
		}
		patched.Spec.Storage.Size = fmt.Sprintf("%dGi", req.SizeGi)
		if err := h.k8s.Patch(ctx, patched, client.MergeFromWithOptions(&fresh, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		updated = *patched
		return nil
	})
	if err != nil {
		slog.ErrorContext(ctx, "chat: resize disk failed", "name", name, "sizeGi", req.SizeGi, "error", err)
		http.Error(w, "failed to resize disk", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat: disk resized", "name", name, "fromGi", current, "toGi", req.SizeGi)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(h.crOnlyResponse(ctx, &updated, h.isPodReady(ctx, updated.Status.PodName)))
}
