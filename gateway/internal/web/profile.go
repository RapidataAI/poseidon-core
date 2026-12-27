package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	packspkg "github.com/RapidataAI/poseidon-core/pkg/packs"
)

// packsResponse is GET /api/packs: the packs the caller's sessions load and the caller's own settings.
type packsResponse struct {
	Packs        []packs.Entry  `json:"packs"`
	Settings     packs.Settings `json:"settings"`
	OutputStyles []string       `json:"outputStyles"`
}

// HandlePacks routes GET /api/packs for Settings › What sessions get.
func (h *Handler) HandlePacks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	userID, ok := h.profileCaller(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	st, err := h.members.Settings(ctx, userID)
	if err == nil {
		cat, revs := h.packCatalog.Overlay(ctx, h.members)
		userPack := packs.UserPack(userID)
		entries := cat.Entries(h.packs.OrgName(), userPack)
		for i := range entries {
			entries[i].Rev = revs[entries[i].Name]
		}
		writeJSON(w, packsResponse{Packs: entries, Settings: st, OutputStyles: outputStylesOf(entries, st.OutputStyle)})
		return
	}
	slog.ErrorContext(ctx, "packs: list failed", "err", err)
	writeJSONError(w, http.StatusInternalServerError, "internal", "failed to load your packs")
}

// HandleUserProfile routes /api/user/profile: GET reads the caller's settings, PUT
// {settings} replaces them. New sessions pick the change up; running ones keep theirs.
func (h *Handler) HandleUserProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.profileCaller(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		st, err := h.members.Settings(ctx, userID)
		if err != nil {
			slog.ErrorContext(ctx, "profile: get failed", "err", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "failed to load your settings")
			return
		}
		writeJSON(w, map[string]any{"settings": st})
	case http.MethodPut:
		var req struct {
			Settings json.RawMessage `json:"settings"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
		st, err := packs.DecodeSettings(req.Settings)
		if err == nil {
			err = h.members.SaveSettings(ctx, userID, st)
		}
		switch {
		case errors.Is(err, packs.ErrInvalidProfile):
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		case err != nil:
			slog.ErrorContext(ctx, "profile: save failed", "err", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "failed to save your settings")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) profileCaller(w http.ResponseWriter, r *http.Request) (string, bool) {
	userID := callerID(r)
	if userID == "" {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "sign in to change your settings")
		return "", false
	}
	return userID, true
}

// HandlePackFile routes /api/packs/{scope}/{name}/files/{path}, …/revisions[/{rev}], …/revert and
// …/skills/{skill}/move (the platform pack is /api/packs/platform/…). GET reads what new sessions
// get; PUT, DELETE, POST …/revert {rev, baseRev} and POST …/move publish live revisions.
func (h *Handler) HandlePackFile(w http.ResponseWriter, r *http.Request) {
	userID := callerID(r)
	if userID == "" {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "sign in to read packs")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/packs/")
	var pack string
	var parts []string
	if tail, ok := strings.CutPrefix(rest, "platform/"); ok {
		pack, parts = "platform", append([]string{"", ""}, strings.SplitN(tail, "/", 2)...)
	} else {
		parts = strings.SplitN(rest, "/", 4)
		if len(parts) >= 2 {
			pack = parts[0] + "/" + parts[1]
		}
	}
	if len(parts) < 3 {
		writeJSONError(w, http.StatusNotFound, "not_found", "want /api/packs/{scope}/{name}/files/{path}")
		return
	}
	if !packs.CanRead(userID, pack) {
		writeJSONError(w, http.StatusNotFound, "not_found", "no such pack")
		return
	}
	switch {
	case parts[2] == "revisions":
		h.packRevisions(w, r, userID, pack, parts)
	case parts[2] == "files" && len(parts) == 4 && r.Method == http.MethodGet:
		h.readPackFile(w, r, pack, parts[3])
	case parts[2] == "files" && len(parts) == 4 && (r.Method == http.MethodPut || r.Method == http.MethodDelete):
		h.publishFile(w, r, userID, pack, parts[3])
	case parts[2] == "revert" && len(parts) == 3 && r.Method == http.MethodPost:
		h.revertPack(w, r, userID, pack)
	case parts[2] == "skills" && len(parts) == 4 && strings.HasSuffix(parts[3], "/move") && r.Method == http.MethodPost:
		h.moveSkill(w, r, userID, pack, strings.TrimSuffix(parts[3], "/move"))
	default:
		writeJSONError(w, http.StatusNotFound, "not_found", "want /api/packs/{scope}/{name}/files/{path}")
	}
}

func (h *Handler) readPackFile(w http.ResponseWriter, r *http.Request, pack, path string) {
	ctx := r.Context()
	if (strings.HasPrefix(pack, "user/") || strings.HasPrefix(pack, "memory/")) && h.members != nil {
		tree, err := h.members.LiveTree(ctx, pack, h.packCatalog.ImageTree)
		if err != nil {
			slog.ErrorContext(ctx, "packs: read file failed", "pack", pack, "err", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "failed to read pack file")
			return
		}
		b, ok := tree[path]
		if !ok {
			writeJSONError(w, http.StatusNotFound, "not_found", "no such pack file")
			return
		}
		writeJSON(w, map[string]string{"path": path, "content": string(b)})
		return
	}
	cat, _ := h.packCatalog.Overlay(ctx, h.members)
	b, err := cat.File(pack, path)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "not_found", "no such pack file")
		return
	}
	writeJSON(w, map[string]string{"path": path, "content": string(b)})
}

func (h *Handler) publishFile(w http.ResponseWriter, r *http.Request, userID, pack, path string) {
	ctx := r.Context()
	if !h.members.CanPublish(ctx, userID, pack) {
		writeJSONError(w, http.StatusForbidden, "forbidden", cannotPublish(pack))
		return
	}
	var req struct {
		Content string `json:"content"`
		BaseRev int64  `json:"baseRev"`
		Message string `json:"message"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, packspkg.MaxPackBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && r.Method == http.MethodPut {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	change := &req.Content
	if r.Method == http.MethodDelete {
		change = nil
	}
	rev, err := h.members.Publish(ctx, pack, req.BaseRev, map[string]*string{path: change},
		packs.Author{ID: userID, Kind: packs.KindHuman}, req.Message, h.packCatalog.ImageTree)
	writePublishResult(w, r, pack, userID, path, rev, err)
}

// revertPack publishes an earlier revision's files as the pack's newest revision.
func (h *Handler) revertPack(w http.ResponseWriter, r *http.Request, userID, pack string) {
	ctx := r.Context()
	if !h.members.CanPublish(ctx, userID, pack) {
		writeJSONError(w, http.StatusForbidden, "forbidden", cannotPublish(pack))
		return
	}
	var req struct {
		Rev     int64 `json:"rev"`
		BaseRev int64 `json:"baseRev"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	old, _, err := h.members.Tree(ctx, pack, req.Rev)
	if errors.Is(err, packs.ErrNoRevision) {
		writeJSONError(w, http.StatusNotFound, "not_found", "no such pack revision")
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "packs: revert read failed", "pack", pack, "rev", req.Rev, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to read that revision")
		return
	}
	rev, err := h.members.Replace(ctx, pack, req.BaseRev, old, packs.Author{ID: userID, Kind: packs.KindHuman},
		fmt.Sprintf("revert to rev %d", req.Rev), h.packCatalog.ImageTree)
	writePublishResult(w, r, pack, userID, "", rev, err)
}

// packRevisions answers …/revisions (the history), …/revisions/{rev} (its changes) and a decision on a proposal.
func (h *Handler) packRevisions(w http.ResponseWriter, r *http.Request, userID, pack string, parts []string) {
	switch {
	case len(parts) == 3 && r.Method == http.MethodGet:
		revs, err := h.members.Revisions(r.Context(), pack)
		if err != nil {
			writeJSONError(w, http.StatusNotFound, "not_found", "no revision history for this pack")
			return
		}
		writeJSON(w, revs)
	case len(parts) == 4 && r.Method == http.MethodGet:
		h.revisionChanges(w, r, userID, pack, parts[3])
	case len(parts) == 4 && r.Method == http.MethodPost:
		h.decideProposal(w, r, userID, pack, parts[3])
	default:
		writeJSONError(w, http.StatusNotFound, "not_found", "want /api/packs/{scope}/{name}/revisions[/{rev}]")
	}
}

// decideProposal answers POST …/revisions/{rev}/approve and …/reject: a person settles an agent's proposal.
func (h *Handler) decideProposal(w http.ResponseWriter, r *http.Request, userID, pack, tail string) {
	ctx := r.Context()
	revStr, verb, _ := strings.Cut(tail, "/")
	rev, err := strconv.ParseInt(revStr, 10, 64)
	if err != nil || (verb != "approve" && verb != "reject") {
		writeJSONError(w, http.StatusNotFound, "not_found", "want POST /api/packs/{scope}/{name}/revisions/{rev}/approve or /reject")
		return
	}
	if h.packDecisions == nil {
		writeJSONError(w, http.StatusNotFound, "not_found", "pack proposals are not configured")
		return
	}
	if !h.members.CanPublish(ctx, userID, pack) {
		writeJSONError(w, http.StatusForbidden, "forbidden", cannotPublish(pack))
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req)
	p, err := h.packDecisions.Decide(ctx, pack, rev, deciderOf(r), verb == "approve", req.Reason)
	var lint *packs.LintError
	switch {
	case errors.Is(err, packs.ErrNotProposed):
		writeJSONError(w, http.StatusConflict, "decided", err.Error())
	case errors.Is(err, packs.ErrOutdated):
		writeJSONError(w, http.StatusConflict, "outdated", err.Error())
	case errors.As(err, &lint):
		writeJSONError(w, http.StatusUnprocessableEntity, "lint", lint.Error())
	case err != nil:
		slog.ErrorContext(ctx, "packs: deciding a proposal failed", "pack", pack, "rev", rev, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to decide the proposal")
	default:
		slog.InfoContext(ctx, "packs: proposal decided", "pack", pack, "rev", rev, "by", userID, "state", p.State)
		writeJSON(w, p)
	}
}

// revisionChanges answers GET …/revisions/{rev}: the files that revision changed against its parent, and
// whether the caller may decide it.
func (h *Handler) revisionChanges(w http.ResponseWriter, r *http.Request, userID, pack, revStr string) {
	ctx := r.Context()
	rev, err := strconv.ParseInt(revStr, 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "not_found", "want /api/packs/{scope}/{name}/revisions/{rev}")
		return
	}
	meta, files, err := h.members.Changes(ctx, pack, rev)
	switch {
	case errors.Is(err, packs.ErrNoRevision):
		writeJSONError(w, http.StatusNotFound, "not_found", "no such pack revision")
	case err != nil:
		slog.ErrorContext(ctx, "packs: changes failed", "pack", pack, "rev", rev, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to read that revision")
	default:
		if files == nil {
			files = []packs.FileChange{}
		}
		writeJSON(w, map[string]any{"revision": meta, "files": files, "canDecide": h.members.CanPublish(ctx, userID, pack)})
	}
}

func cannotPublish(pack string) string {
	switch {
	case pack == "platform":
		return "the platform pack ships with Poseidon and changes by pull request"
	case strings.HasPrefix(pack, "user/"):
		return "a personal pack can be changed only by its owner"
	case strings.HasPrefix(pack, "org/"):
		return "an org pack can be changed only by people who manage it"
	}
	return "you may not edit " + pack
}

// moveSkill moves (or with keep, copies) skills/{skill}/ into another org or user pack.
func (h *Handler) moveSkill(w http.ResponseWriter, r *http.Request, userID, pack, skill string) {
	ctx := r.Context()
	var req struct {
		To        string `json:"to"`
		Keep      bool   `json:"keep"`
		BaseRev   int64  `json:"baseRev"`
		ToBaseRev int64  `json:"toBaseRev"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.To == pack {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "pick a different pack to move it to")
		return
	}
	if pack == "platform" {
		writeJSONError(w, http.StatusForbidden, "forbidden", "a platform skill cannot be moved or copied: no other pack may shadow it")
		return
	}
	if !h.members.CanPublish(ctx, userID, req.To) {
		writeJSONError(w, http.StatusForbidden, "forbidden", cannotPublish(req.To))
		return
	}
	if !req.Keep && !h.members.CanPublish(ctx, userID, pack) {
		writeJSONError(w, http.StatusForbidden, "forbidden", cannotPublish(pack))
		return
	}
	src, dst, err := h.members.MoveSkill(ctx, pack, req.To, skill, req.BaseRev, req.ToBaseRev, req.Keep,
		packs.Author{ID: userID, Kind: packs.KindHuman}, h.packCatalog.ImageTree)
	if req.Keep {
		src = dst
	}
	switch {
	case errors.Is(err, packs.ErrNoSkill):
		writeJSONError(w, http.StatusNotFound, "not_found", fmt.Sprintf("%s has no skill %q", pack, skill))
	case errors.Is(err, packs.ErrSkillExists):
		writeJSONError(w, http.StatusConflict, "conflict", fmt.Sprintf("%s already has a skill called %q", req.To, skill))
	default:
		writePublishResult(w, r, pack, userID, "skills/"+skill, src, err)
	}
}

func writePublishResult(w http.ResponseWriter, r *http.Request, pack, userID, path string, rev packs.Revision, err error) {
	ctx := r.Context()
	var stale *packs.StaleError
	var lint *packs.LintError
	switch {
	case errors.As(err, &stale):
		files := map[string]string{}
		for p, b := range stale.Files {
			files[p] = string(b)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "stale", "currentRev": stale.Current, "files": files,
			"message": fmt.Sprintf("someone published rev %d first; reload and re-apply your change", stale.Current)})
	case errors.As(err, &lint):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "lint", "message": lint.Error(), "lint": lint.Findings})
	case errors.Is(err, packs.ErrInvalidPack):
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
	case err != nil:
		slog.ErrorContext(ctx, "packs: publish failed", "pack", pack, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to publish")
	default:
		slog.InfoContext(ctx, "packs: published", "pack", pack, "rev", rev.Rev, "by", userID, "path", path)
		writeJSON(w, map[string]any{"rev": rev.Rev, "state": rev.State, "sha256": rev.SHA256})
	}
}

// outputStylesOf lists "", the styles the caller's loaded skills declare, and their saved one if no pack ships it now.
func outputStylesOf(entries []packs.Entry, saved string) []string {
	out := []string{""}
	for _, e := range entries {
		for _, s := range e.Skills {
			if e.On && s.OutputStyle != "" && s.OverriddenBy == "" && s.IgnoredFor == "" && !slices.Contains(out, s.OutputStyle) {
				out = append(out, s.OutputStyle)
			}
		}
	}
	if !slices.Contains(out, saved) {
		out = append(out, saved)
	}
	return out
}

// deciderOf is the signed-in caller as the person a pack decision names.
func deciderOf(r *http.Request) moduleapi.Person {
	if u := auth.UserFromContext(r.Context()); u != nil {
		return moduleapi.Person{ID: u.ID, Email: u.Email, Name: u.Name}
	}
	return moduleapi.Person{}
}
