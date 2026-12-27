package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// userCredentialSecret returns the per-user credential Secret a vessel mounts, or "" when it runs on
// the shared credentials alone; claimCredentialRefs keeps it to at most one.
func userCredentialSecret(v *poseidonv1alpha1.Vessel) string {
	for _, ref := range v.Spec.CredentialRefs {
		if usercreds.IsUserSecret(ref.SecretRef) {
			return ref.SecretRef
		}
	}
	return ""
}

// setCredentialsRequest is the body for POST /api/sessions/{id}/credentials. TokenID picks an entry of
// the caller's own login in Module ("" is the module serving the session's harness); "" lets it pick.
type setCredentialsRequest struct {
	Module  string `json:"module,omitempty"`
	TokenID string `json:"tokenId,omitempty"`
}

// handleSetCredentials points a session at the caller's own credentials without moving its ownership:
// board ownership is who the work belongs to, this is whose account pays for it.
//
// A caller may only mount their own credential: a mounted token is readable from the
// session's terminal, so mounting someone else's would hand it over.
//
// The swap only takes effect on the next container start, so a running pod is
// restarted off its retained PVC (the conversation continues), and any warm pin
// is lifted so the next idle-sleep is not blocked either.
func (h *sessionActions) handleSetCredentials(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()

	var req setCredentialsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	userID := callerID(r)
	if userID == "" {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "sign in to choose a credential")
		return
	}
	tokenID := strings.TrimSpace(req.TokenID)
	module := strings.TrimSpace(req.Module)

	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "session not found")
			return
		}
		slog.ErrorContext(ctx, "set credentials: failed to get session", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to get session")
		return
	}

	if vesselspec.NeedsOwnerCredential(&v) && userID != v.Spec.OwnerID {
		writeJSONError(w, http.StatusConflict, "owner_credentials_required",
			"only the new owner can claim credentials for a reassigned session")
		return
	}
	refs, missing, err := h.claimCredentialRefs(ctx, &v, userID, agents.Pick{Module: module, TokenID: tokenID})
	if missing != nil {
		writeJSONError(w, missing.Status, missing.Code, missing.Message)
		return
	}
	if err != nil {
		writeOwnerCredentialError(ctx, w, err)
		return
	}

	patched, err := h.applyClaimedCredentials(ctx, name, userID, refs)
	if errors.Is(err, errOwnerMismatch) {
		writeJSONError(w, http.StatusConflict, "owner_credentials_required",
			"only the new owner can claim credentials for a reassigned session")
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "failed to set session credentials", "name", name, "to", userID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to set session credentials")
		return
	}
	h.dropPodKey(name)

	if err := h.restartVessel(ctx, patched); err != nil {
		slog.WarnContext(ctx, "set credentials: failed to restart vessel for credential remount", "name", name, "err", err)
	}

	slog.InfoContext(ctx, "switched session credentials",
		"name", name,
		"from_secret", userCredentialSecret(&v),
		"to", userID,
		"module", module,
		"token", tokenID,
		"to_secret", userCredentialSecret(patched),
	)

	writeJSON(w, h.sessionResponseFromDB(ctx, patched))
}

var errOwnerMismatch = errors.New("caller is not the vessel owner")

// claimCredentialRefs resolves the vessel's refs on userID's credentials: the shared ones it keeps, what
// each module picks from theirs (pick's entry for its module, every other keeping its pin when the vessel
// already mounts userID's Secret), the keys it bills, and hook keys.
func (h *sessionActions) claimCredentialRefs(
	ctx context.Context, v *poseidonv1alpha1.Vessel, userID string, pick agents.Pick,
) ([]poseidonv1alpha1.CredentialRef, *moduleapi.SpawnError, error) {
	sel := vesselSelection(v, "")
	if se := h.agents.Check(sel); se != nil {
		return nil, se, nil
	}
	refs := make([]poseidonv1alpha1.CredentialRef, 0, len(v.Spec.CredentialRefs)+1)
	for _, cr := range v.Spec.CredentialRefs {
		if usercreds.IsUserSecret(cr.SecretRef) || cr.SecretRef == usercreds.SharedSecretName {
			continue
		}
		refs = append(refs, cr)
	}
	var store agents.Store
	if h.userCreds != nil {
		store = h.userCreds
		pick.Mounted = nil
		if mine, ok, err := h.userCreds.OwnerSecret(ctx, userID); err != nil {
			return nil, nil, err
		} else if ok {
			pick.Mounted = mountedFrom(v, mine)
		}
	}
	refs, missing, err := h.agents.MountAll(ctx, store, sel, moduleapi.ViaDashboard,
		userID, pick, refs)
	if err != nil || missing != nil {
		return nil, missing, err
	}
	refs = h.createHooks.Remount(ctx, v, userID, refs)
	return refs, nil, nil
}

// mountedFrom is what v mounts from the Secret named secret, env var to data key; nil when it mounts none.
func mountedFrom(v *poseidonv1alpha1.Vessel, secret string) map[string]string {
	var out map[string]string
	for _, ref := range v.Spec.CredentialRefs {
		if ref.SecretRef != secret {
			continue
		}
		for key, env := range ref.EnvMapping {
			if out == nil {
				out = map[string]string{}
			}
			out[env] = key
		}
	}
	return out
}

// applyClaimedCredentials patches Spec.CredentialRefs with an optimistic lock, clearing
// NeedsOwnerCredentialAnnotation and updating CredentialChangedAtAnnotation for running pods.
func (h *sessionActions) applyClaimedCredentials(
	ctx context.Context, name, userID string, refs []poseidonv1alpha1.CredentialRef,
) (*poseidonv1alpha1.Vessel, error) {
	key := client.ObjectKey{Namespace: h.namespace, Name: name}
	if _, err := h.dropLimitResumes(ctx, key); err != nil {
		return nil, err
	}
	var out *poseidonv1alpha1.Vessel
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, key, &cur); err != nil {
			return err
		}
		if vesselspec.NeedsOwnerCredential(&cur) && userID != cur.Spec.OwnerID {
			return errOwnerMismatch
		}
		patched := cur.DeepCopy()
		patched.Spec.CredentialRefs = refs
		patched.Spec.KeepWarm = false
		patched.Spec.KeepWarmUntil = nil
		if patched.Annotations == nil {
			patched.Annotations = map[string]string{}
		}
		delete(patched.Annotations, vesselspec.NeedsOwnerCredentialAnnotation)
		if cur.Status.Phase == poseidonv1alpha1.VesselPhaseRunning {
			patched.Annotations[vesselspec.CredentialChangedAtAnnotation] = vesselspec.CredentialChangedAtValue(time.Now(), cur.Status.StartTime)
		} else {
			delete(patched.Annotations, vesselspec.CredentialChangedAtAnnotation)
		}
		if err := h.k8s.Patch(ctx, patched, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		out = patched
		return nil
	})
	if err != nil {
		return out, err
	}
	cleared, err := h.dropLimitResumes(ctx, key)
	if err != nil {
		slog.WarnContext(ctx, "set credentials: cancel the limit resume failed", "name", name, "err", err)
		return out, nil
	}
	return cleared, nil
}

// dropLimitResumes cancels a vessel's scheduled usage-limit resumes, which a switched login would otherwise
// pay for: once before the spec changes, and again after for one scheduled in between.
func (h *sessionActions) dropLimitResumes(ctx context.Context, key client.ObjectKey) (*poseidonv1alpha1.Vessel, error) {
	var out *poseidonv1alpha1.Vessel
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, key, &cur); err != nil {
			return err
		}
		base := cur.DeepCopy()
		if !cur.Status.ClearLimitResumes() {
			out = &cur
			return nil
		}
		if err := h.k8s.Status().Patch(ctx, &cur, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		out = &cur
		return nil
	})
	return out, err
}

// ensureOwnerCredentials claims a reassigned vessel's credentials when its new owner triggers
// a wake/prompt/answer/restart, refusing other callers or stale running pods.
func (h *sessionsHandler) ensureOwnerCredentials(
	ctx context.Context, w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel, allowStale bool,
) (*poseidonv1alpha1.Vessel, bool) {
	if !vesselspec.NeedsOwnerCredential(v) {
		if !allowStale && vesselspec.CredentialStale(v) {
			writeJSONError(w, http.StatusConflict, "credentials_restarting",
				"this session is still restarting to apply updated credentials; try again in a moment")
			return nil, false
		}
		return v, true
	}
	userID := callerID(r)
	if userID == "" || userID != v.Spec.OwnerID {
		writeJSONError(w, http.StatusConflict, "owner_credentials_required",
			"this session was reassigned; its new owner must open or wake it first to attach their credentials")
		return nil, false
	}
	refs, missing, err := h.actions.claimCredentialRefs(ctx, v, userID, agents.Pick{})
	if missing != nil {
		writeJSONError(w, missing.Status, missing.Code, missing.Message)
		return nil, false
	}
	if err != nil {
		writeOwnerCredentialError(ctx, w, err)
		return nil, false
	}
	patched, err := h.actions.applyClaimedCredentials(ctx, v.Name, userID, refs)
	if errors.Is(err, errOwnerMismatch) {
		writeJSONError(w, http.StatusConflict, "owner_credentials_required",
			"this session was reassigned; its new owner must open or wake it first to attach their credentials")
		return nil, false
	}
	if err != nil {
		slog.ErrorContext(ctx, "claim owner credentials failed", "name", v.Name, "to", userID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to attach your credentials")
		return nil, false
	}
	h.dropPodKey(v.Name)
	if patched.Status.Phase == poseidonv1alpha1.VesselPhaseRunning {
		if err := h.actions.restartVessel(ctx, patched); err != nil {
			slog.WarnContext(ctx, "claim owner credentials: restart failed", "name", v.Name, "err", err)
			writeJSONError(w, http.StatusInternalServerError, "internal",
				"your credentials were attached, but restarting the previous pod failed; try again")
			return nil, false
		}
		_ = h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: v.Name}, patched)
	}
	return patched, true
}
