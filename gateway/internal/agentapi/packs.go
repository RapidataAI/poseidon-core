package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	gwpacks "github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	packspkg "github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// PacksHandler serves pack revisions to vessels and publishes the agents' changes.
type PacksHandler struct {
	Store *gwpacks.Store
	Cache gwpacks.ArchiveCache // nil builds every request from Postgres
	Image gwpacks.ImageTree    // a pack's image copy: its files before the first store revision
	Chats chatAuthorResolver
	// Actions surfaces each publish in the calling chat; nil skips the note.
	Actions actionRecorder
}

type publishRequest struct {
	BaseRev    int64              `json:"baseRev"`
	Message    string             `json:"message"`
	Files      map[string]*string `json:"files"`
	SessionKey string             `json:"sessionKey"`
}

// HandleFiles implements /agent/packs/{scope}/{name}: GET returns the newest live revision's
// files as JSON, POST publishes {baseRev, message, files} as the vessel owner (a proposal
// when it touches the store's ApprovalPaths, or when the owner may not publish an org pack).
// GET …/revisions lists its history and GET …/revisions/{rev} the files that revision changed.
// A user pack answers only for its owner; a chat someone else opened on the vessel is refused.
func (h *PacksHandler) HandleFiles(w http.ResponseWriter, r *http.Request) {
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if v.Spec.Profile != "" {
		http.Error(w, ErrProfileRefused.Error(), http.StatusForbidden)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/agent/packs/"), "/")
	if parts := strings.Split(rest, "/"); len(parts) == 4 && parts[2] == "proposals" {
		name := parts[0] + "/" + parts[1]
		rev, err := strconv.ParseInt(parts[3], 10, 64)
		if !gwpacks.ValidPackName(name) || err != nil || rev <= 0 {
			http.Error(w, "want DELETE /agent/packs/{org|user}/{name}/proposals/{rev}", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodDelete {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.withdrawProposal(w, r, v, name, rev)
		return
	}
	if parts := strings.Split(rest, "/"); len(parts) >= 3 && parts[2] == "revisions" {
		h.readRevisions(w, r, v, parts)
		return
	}
	name := rest
	if !gwpacks.ValidPackName(name) {
		http.Error(w, "want /agent/packs/{org|user}/{name}", http.StatusNotFound)
		return
	}
	ctx := r.Context()
	if strings.HasPrefix(name, "user/") && !h.authorizeUserPack(w, r, v, name) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.readPackFiles(w, r, name)
	case http.MethodPost:
		var req publishRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, packspkg.MaxPackBytes)).Decode(&req); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		if len(req.Files) == 0 {
			http.Error(w, "files is empty: nothing to publish", http.StatusBadRequest)
			return
		}
		key, ok := callerSessionKey(r, req.SessionKey)
		if !ok {
			http.Error(w, "sessionKey and "+SessionHeader+" name different sessions", http.StatusBadRequest)
			return
		}
		who, status, why := sessionOwner(ctx, h.Chats, v, key)
		if status != 0 {
			http.Error(w, why, status)
			return
		}
		live, guarded := h.publishesLive(ctx, who, name)
		publish, adminDecides := h.Store.PublishAsAgent, false
		if !live {
			if !gwpacks.CanPropose(who, name) {
				http.Error(w, "the person this session acts for may not publish "+name, http.StatusForbidden)
				return
			}
			publish, adminDecides = h.Store.ProposeAsAgent, true
		}
		sessionKey := key
		rev, withdrawn, err := publish(ctx, name, req.BaseRev, req.Files,
			gwpacks.Author{ID: who, Kind: gwpacks.KindAgent, Vessel: v.Name}, sessionKey, req.Message, h.Image)
		var stale *gwpacks.StaleError
		var lint *gwpacks.LintError
		switch {
		case errors.As(err, &stale):
			writeJSON(w, http.StatusConflict,
				map[string]any{"error": "stale", "currentRev": stale.Current, "files": textFiles(stale.Files)})
		case errors.As(err, &lint):
			writeJSON(w, http.StatusUnprocessableEntity,
				map[string]any{"error": "lint", "message": lint.Error(), "lint": lint.Findings})
		case err != nil:
			slog.ErrorContext(ctx, "agent packs: propose failed", "pack", name, "err", err)
			http.Error(w, "failed to propose", http.StatusInternalServerError)
		default:
			resp := map[string]any{"pack": name, "rev": rev.Rev, "state": rev.State, "sha256": rev.SHA256, "actingAs": who}
			setNonEmpty(resp, "withdrawnRevs", withdrawn)
			setNonEmpty(resp, "warnings", rev.Warnings)
			head, kind, status := "Published `%s` r%d", chatstore.ActionPackPublish, http.StatusOK
			if rev.State == gwpacks.StateProposed {
				head, kind, status = "Proposed a change to `%s` (proposal %d)", chatstore.ActionPackPropose, http.StatusAccepted
				resp["next"] = "It changes a file only a person may change, so nothing changes until " + who +
					" approves it on the card in this chat; end your turn. You are woken with the decision."
				if adminDecides && guarded {
					resp["next"] = "This vessel is shared with another person, so a change to " + name + " waits for an admin's " +
						"review in their Inbox rather than going live. Tell " + who + " so and end your turn; you are woken with the decision."
				} else if adminDecides {
					resp["next"] = "Only people who manage " + name + " may change it, so one of them decides this from their Inbox. Tell " +
						who + " it waits for their approval and that the decision comes back to this chat, so nobody needs " +
						"to be asked; end your turn. You are woken with the decision: pass it on."
				}
			}
			slog.InfoContext(ctx, "agent packs: published", "pack", name, "rev", rev.Rev, "state", rev.State,
				"vessel", v.Name, "actingAs", who)
			recordAction(ctx, h.Actions, v, sessionKey, packNote(head, name, rev.Rev, req.Message, req.Files),
				chatstore.MsgAction{Kind: kind, Pack: name, Rev: rev.Rev})
			writeJSON(w, status, resp)
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *PacksHandler) withdrawProposal(w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel, name string, rev int64) {
	ctx := r.Context()
	reqSession := noteSessionKey(r, "")
	prop, err := h.Store.Withdraw(ctx, name, rev, v.Name, reqSession)
	switch {
	case errors.Is(err, gwpacks.ErrNotProposed):
		http.Error(w, err.Error(), http.StatusNotFound)
	case err != nil:
		slog.ErrorContext(ctx, "agent packs: withdraw failed", "pack", name, "rev", rev, "err", err)
		http.Error(w, "failed to withdraw proposal", http.StatusInternalServerError)
	default:
		sessionKey := prop.SessionKey
		if sessionKey == "" {
			sessionKey = reqSession
		}
		slog.InfoContext(ctx, "agent packs: proposal withdrawn", "pack", name, "rev", prop.Rev, "vessel", v.Name)
		recordAction(ctx, h.Actions, v, sessionKey, fmt.Sprintf("Withdrew proposal %d on `%s`", prop.Rev, name),
			chatstore.MsgAction{Kind: chatstore.ActionPackWithdrawn, Pack: name, Rev: prop.Rev})
		writeJSON(w, http.StatusOK, map[string]any{"pack": name, "rev": prop.Rev, "state": prop.State})
	}
}

// current is the newest live revision and its files; rev 0 is the image copy.
func (h *PacksHandler) current(r *http.Request, name string) (int64, packspkg.Tree, error) {
	latest, err := h.Store.LatestLive(r.Context(), []string{name})
	if err != nil {
		return 0, nil, err
	}
	if rev, ok := latest[name]; ok {
		t, _, err := h.Store.Tree(r.Context(), name, rev.Rev)
		return rev.Rev, t, err
	}
	var t packspkg.Tree
	if h.Image != nil {
		t, _ = h.Image(name)
	}
	return 0, t, nil
}

func textFiles(t packspkg.Tree) map[string]string {
	out := make(map[string]string, len(t))
	for p, b := range t {
		out[p] = string(b)
	}
	return out
}

// HandleBundle implements GET /agent/packs: the org, team and user packs the calling vessel's snapshot
// pins, cut to its profile, as one gzip tar (gwpacks.Store.Bundle); X-Pack-SHA256 is its tree hash.
func (h *PacksHandler) HandleBundle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if v.Spec.Snapshot == nil {
		http.Error(w, "vessel not pinned yet: read /agent/snapshot first", http.StatusServiceUnavailable)
		return
	}
	bundleSnap := v.Spec.Snapshot
	if !SharedPolicyFromContext(r.Context()).Allowed(sharedpolicy.CapPersonalPacks) {
		bundleSnap = gwpacks.WithoutUserPacks(bundleSnap)
	}
	b, sha, err := h.Store.Bundle(r.Context(), h.Cache, bundleSnap)
	switch {
	case errors.Is(err, packspkg.ErrIncomplete):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "packs: bundle failed", "vessel", v.Name, "error", err)
		http.Error(w, "failed to build the bundle", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("X-Pack-SHA256", sha)
	w.Header().Set("ETag", `"`+sha+`"`)
	_, _ = w.Write(b)
}

// publishesLive reports whether who's change to name goes live; guarded when only the vessel being shared
// beyond its owner turned an admin's org change into a proposal.
func (h *PacksHandler) publishesLive(ctx context.Context, who, name string) (live, guarded bool) {
	live = h.Store.CanPublish(ctx, who, name)
	if !live || !strings.HasPrefix(name, "org/") {
		return live, false
	}
	shared := SharedPolicyFromContext(ctx).Shared()
	return !shared, shared
}

func (h *PacksHandler) authorizeUserPack(
	w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel, name string,
) bool {
	ctx := r.Context()
	var key string
	if r.Method == http.MethodGet {
		key = r.URL.Query().Get("sessionKey")
	} else {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, packspkg.MaxPackBytes))
		if err != nil {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return false
		}
		var peek struct {
			SessionKey string `json:"sessionKey"`
		}
		_ = json.Unmarshal(body, &peek)
		key = peek.SessionKey
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	key, ok := callerSessionKey(r, key)
	if !ok {
		http.Error(w, "sessionKey and "+SessionHeader+" name different sessions", http.StatusBadRequest)
		return false
	}
	author, status, why := sessionOwner(ctx, h.Chats, v, key)
	if status != 0 {
		http.Error(w, why, status)
		return false
	}
	if !gwpacks.CanRead(author, name) {
		http.Error(w, "a personal pack is readable only for its owner", http.StatusForbidden)
		return false
	}
	return true
}

func (h *PacksHandler) readPackFiles(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	rev, tree, err := h.current(r, name)
	if err != nil {
		slog.ErrorContext(ctx, "agent packs: read failed", "pack", name, "err", err)
		http.Error(w, "failed to read the pack", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pack": name, "rev": rev, "files": textFiles(tree)})
}

// readRevisions answers GET /agent/packs/{scope}/{name}/revisions[/{rev}] from the same store as /api/packs.
func (h *PacksHandler) readRevisions(w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel, parts []string) {
	const want = "want GET /agent/packs/{org|user}/{name}/revisions[/{rev}]"
	name := parts[0] + "/" + parts[1]
	if !gwpacks.ValidPackName(name) || len(parts) > 4 {
		http.Error(w, want, http.StatusNotFound)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if strings.HasPrefix(name, "user/") && !h.authorizeUserPack(w, r, v, name) {
		return
	}
	ctx := r.Context()
	if len(parts) == 3 {
		revs, err := h.Store.Revisions(ctx, name)
		if err != nil {
			slog.ErrorContext(ctx, "agent packs: revisions failed", "pack", name, "err", err)
			http.Error(w, "failed to list revisions", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, revs)
		return
	}
	rev, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || rev <= 0 {
		http.Error(w, want, http.StatusNotFound)
		return
	}
	meta, files, err := h.Store.Changes(ctx, name, rev)
	switch {
	case errors.Is(err, gwpacks.ErrNoRevision):
		http.Error(w, "no such pack revision", http.StatusNotFound)
	case err != nil:
		slog.ErrorContext(ctx, "agent packs: changes failed", "pack", name, "rev", rev, "err", err)
		http.Error(w, "failed to read that revision", http.StatusInternalServerError)
	default:
		if files == nil {
			files = []gwpacks.FileChange{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"revision": meta, "files": files})
	}
}

// setNonEmpty puts v in m under k unless it is empty, so the response leaves the key out.
func setNonEmpty[T any](m map[string]any, k string, v []T) {
	if len(v) > 0 {
		m[k] = v
	}
}
