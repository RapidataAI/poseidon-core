package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/attention"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// handleDismissBlocked acknowledges a session's current blocked state so it
// leaves the owner's inbox without deleting the session. It records the *live*
// block signature (computed server-side from phase + PRs, never trusted from the
// client) on a gateway-owned annotation; the inbox suppresses the item only
// while that signature still holds, so a later closed PR or crash re-surfaces
// it. Acknowledging books no compute, so — like setWorkState and tags — it isn't
// RBAC gated. A session that isn't currently blocked is a no-op (200), which
// keeps the action idempotent under the poll/click race.
func (h *sessionActions) handleDismissBlocked(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()

	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		slog.ErrorContext(ctx, "dismiss blocked: failed to get session", "name", name, "error", err)
		http.Error(w, "failed to get session", http.StatusInternalServerError)
		return
	}

	reason, sig, blocked := attention.BlockState(string(v.Status.Phase), h.blockPRs(ctx, name))
	if !blocked {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, &v))
		return
	}

	patched := v.DeepCopy()
	if patched.Annotations == nil {
		patched.Annotations = map[string]string{}
	}
	patched.Annotations[vessel.BlockedDismissAnnotation] = sig
	if err := h.k8s.Patch(ctx, patched, client.MergeFrom(&v)); err != nil {
		slog.ErrorContext(ctx, "failed to dismiss blocked session", "name", name, "error", err)
		http.Error(w, "failed to dismiss blocked session", http.StatusInternalServerError)
		return
	}

	slog.InfoContext(ctx, "dismissed blocked session", "name", name, "reason", reason, "signature", sig)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, patched))
}

// ownerWaiting is attention.Waiting with the owner's question dismissal applied.
func ownerWaiting(v *poseidonv1alpha1.Vessel) (bool, string, *time.Time) {
	return attention.Waiting(v, v.Annotations[vessel.QuestionDismissAnnotation])
}

// handleDismissQuestion waves off a session's current "needs your input"
// question so it leaves the owner's inbox and chat without answering it. It
// records every pending question ID (computed server-side, never trusted from the
// client) on a gateway-owned annotation, so only a question asked later
// re-surfaces. Books no compute, so
// like dismiss-blocked it isn't RBAC gated. A session not currently waiting is a
// no-op (200), keeping the action idempotent under the poll/click race.
func (h *sessionActions) handleDismissQuestion(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()

	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		slog.ErrorContext(ctx, "dismiss question: failed to get session", "name", name, "error", err)
		http.Error(w, "failed to get session", http.StatusInternalServerError)
		return
	}

	waiting, reason, _ := ownerWaiting(&v)
	if !waiting {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, &v))
		return
	}

	patched := v.DeepCopy()
	if patched.Annotations == nil {
		patched.Annotations = map[string]string{}
	}
	sig := attention.QuestionSignature(&v)
	patched.Annotations[vessel.QuestionDismissAnnotation] = sig
	if err := h.k8s.Patch(ctx, patched, client.MergeFrom(&v)); err != nil {
		slog.ErrorContext(ctx, "failed to dismiss question", "name", name, "error", err)
		http.Error(w, "failed to dismiss question", http.StatusInternalServerError)
		return
	}

	slog.InfoContext(ctx, "dismissed question", "name", name, "reason", reason, "signature", sig)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, patched))
}

// handleDismissDraftPR clears one open draft pull request (?repo= and ?number=)
// from the owner's inbox without marking it ready for review. It is the escape
// hatch the other two dismissals don't cover: the draft bucket reads a
// per-vessel mirror of the PR's state that only the `pull_request` webhook
// writes, so a card whose PR that webhook can never speak for again — a
// creation-time link recorded for a PR that does not exist, a delivery that
// never landed — has no other way out. Keyed per PR (a vessel can carry one
// draft per repo) and permanent for that number, since nothing about the PR
// changing is what the owner is waiting for. Books no compute, so like the
// other dismissals it isn't RBAC gated; a PR this vessel isn't currently
// tracking as an open draft is a no-op (200), keeping it idempotent under the
// poll/click race.
func (h *sessionActions) handleDismissDraftPR(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()

	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	number, err := strconv.Atoi(r.URL.Query().Get("number"))
	if repo == "" || err != nil || number <= 0 {
		http.Error(w, "repo and a positive number are required", http.StatusBadRequest)
		return
	}

	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		slog.ErrorContext(ctx, "dismiss draft PR: failed to get session", "name", name, "error", err)
		http.Error(w, "failed to get session", http.StatusInternalServerError)
		return
	}

	if !h.tracksOpenDraftPR(ctx, name, repo, number) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, &v))
		return
	}

	patched := v.DeepCopy()
	if patched.Annotations == nil {
		patched.Annotations = map[string]string{}
	}
	// The key is a hash, so the value carries the readable pair — both for
	// `kubectl describe` and because the inbox recovers the PR identity from it.
	patched.Annotations[vessel.DraftPRDismissAnnotationPrefix+vessel.DraftPRHash(repo, number)] = fmt.Sprintf("%s#%d", repo, number)
	if err := h.k8s.Patch(ctx, patched, client.MergeFrom(&v)); err != nil {
		slog.ErrorContext(ctx, "failed to dismiss draft PR", "name", name, "repo", repo, "number", number, "error", err)
		http.Error(w, "failed to dismiss draft PR", http.StatusInternalServerError)
		return
	}

	slog.InfoContext(ctx, "dismissed draft PR", "name", name, "repo", repo, "number", number)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, patched))
}

// tracksOpenDraftPR reports whether the vessel's work record still carries
// (repo, number) as an open draft — the only state a dismissal has anything to
// suppress.
func (h *sessionActions) tracksOpenDraftPR(ctx context.Context, name, repo string, number int) bool {
	rec, err := h.items.WorkRecordByVessel(ctx, name)
	if err != nil {
		slog.WarnContext(ctx, "dismiss draft PR: read work record failed", "vessel", name, "err", err)
		return false
	}
	for _, pr := range rec.PRs {
		if pr.Repo == repo && pr.Number == number {
			return pr.Draft && strings.EqualFold(pr.State, "open")
		}
	}
	return false
}

// blockPRs returns the PR set the block rule needs for one vessel, read from the
// Postgres work record (the inbox's own source for PRs).
func (h *sessionActions) blockPRs(ctx context.Context, name string) []attention.PR {
	rec, err := h.items.WorkRecordByVessel(ctx, name)
	if err != nil {
		slog.WarnContext(ctx, "dismiss blocked: read work record failed", "vessel", name, "err", err)
		return nil
	}
	prs := make([]attention.PR, 0, len(rec.PRs))
	for _, pr := range rec.PRs {
		prs = append(prs, attention.PR{Repo: pr.Repo, Number: pr.Number, State: pr.State})
	}
	return prs
}
