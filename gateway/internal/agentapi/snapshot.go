package agentapi

import (
	"errors"
	"log/slog"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	gwpacks "github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// SnapshotHandler serves GET /agent/snapshot, and POST to re-pin the vessel to its owner's newest
// packs (a pack the agent just published); the pod picks them up on `poseidon-init refresh`.
type SnapshotHandler struct {
	K8s   client.Client
	Packs *gwpacks.Resolver    // nil-safe
	Cache gwpacks.ArchiveCache // nil builds every bundle from Postgres
	// Features are the enabled modules and core integrations the vessel's requires: gates read.
	Features []string
}

// Handle returns the calling vessel's pinned packs, pinning an unpinned vessel now; 503 while its
// owner's packs cannot be resolved, which the pod waits out.
func (h *SnapshotHandler) Handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodPost && !h.repin(r, v) {
		http.Error(w, "failed to update packs", http.StatusInternalServerError)
		return
	}
	s := v.Spec.Snapshot
	if s == nil {
		s = h.pinAtFirstBoot(r, v)
	}
	if s == nil {
		http.Error(w, "the owner's packs cannot be resolved yet", http.StatusServiceUnavailable)
		return
	}
	resp := packs.Snapshot{Image: s.Image, Settings: &packs.Settings{}, Features: append([]string{}, h.Features...)}
	if s.Settings != nil {
		resp.Settings = &packs.Settings{
			OutputStyle: s.Settings.OutputStyle, NotifyTerminal: s.Settings.NotifyTerminal,
			DisableAutoCompact: s.Settings.DisableAutoCompact, AutoCompactWindow: s.Settings.AutoCompactWindow,
			ProgressUpdates: s.Settings.ProgressUpdates,
		}
	}
	if v.Spec.Profile != "" {
		resp.Profile = gwpacks.ProfileOf(s)
		if resp.Profile == nil {
			p := ProfileFromContext(r.Context())
			resp.Profile = &packs.Profile{Name: v.Spec.Profile, Skills: p.Skills, Web: p.Web}
		}
	}
	if h.Packs != nil {
		bundleSnap := s
		if !SharedPolicyFromContext(r.Context()).Allowed(sharedpolicy.CapPersonalPacks) {
			bundleSnap = gwpacks.WithoutUserPacks(s)
		}
		_, sha, err := h.Packs.Store.Bundle(r.Context(), h.Cache, bundleSnap)
		switch {
		case errors.Is(err, packs.ErrIncomplete):
			slog.WarnContext(r.Context(), "packs: no bundle; the vessel waits for a re-pin", "vessel", v.Name, "err", err)
		case err != nil:
			slog.ErrorContext(r.Context(), "packs: bundle failed", "vessel", v.Name, "err", err)
			http.Error(w, "failed to assemble the vessel's packs", http.StatusInternalServerError)
			return
		}
		resp.Bundle = sha
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *SnapshotHandler) pinAtFirstBoot(r *http.Request, v *poseidonv1alpha1.Vessel) *poseidonv1alpha1.Snapshot {
	ctx := r.Context()
	s := h.Packs.ResolveOrUnpinned(ctx, v.Spec.OwnerID)
	if s == nil || h.K8s == nil {
		return s
	}
	s.Image = v.Spec.Image
	base := v.DeepCopy()
	v.Spec.Snapshot = s
	if err := h.K8s.Patch(ctx, v, client.MergeFrom(base)); err != nil {
		slog.WarnContext(ctx, "packs: pinning at first boot failed; serving it unpinned on the CR", "vessel", v.Name, "err", err)
	}
	return s
}

// repin moves a pinned vessel to its owner's newest packs, keeping its image; an unpinned vessel
// and one already current are left alone.
func (h *SnapshotHandler) repin(r *http.Request, v *poseidonv1alpha1.Vessel) bool {
	ctx := r.Context()
	fresh, err := h.Packs.Resolve(ctx, v.Spec.OwnerID)
	if err != nil {
		slog.ErrorContext(ctx, "packs: agent re-pin failed", "vessel", v.Name, "err", err)
		return false
	}
	if v.Spec.Snapshot == nil || fresh == nil || len(gwpacks.Diff(v.Spec.Snapshot, fresh)) == 0 || h.K8s == nil {
		return true
	}
	fresh.Image = v.Spec.Snapshot.Image
	base := v.DeepCopy()
	v.Spec.Snapshot = fresh
	if err := h.K8s.Patch(ctx, v, client.MergeFrom(base)); err != nil {
		slog.ErrorContext(ctx, "packs: agent re-pin failed", "vessel", v.Name, "err", err)
		return false
	}
	slog.InfoContext(ctx, "packs: re-pinned by the agent", "vessel", v.Name)
	return true
}
