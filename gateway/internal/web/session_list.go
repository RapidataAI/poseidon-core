package web

import (
	"context"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// feedSessions names GET /api/sessions in its phase timings.
const feedSessions = "sessions"

// listSessions lists the CRs once, then serves the lister's cards or core's feed.
// A database error fails closed with 503 rather than falling back to unfiltered CRs.
func (h *sessionsHandler) listSessions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	summary := false
	switch view := r.URL.Query().Get("view"); view {
	case "":
	case viewSummary:
		summary = true
	default:
		moduleapi.WriteError(w, http.StatusBadRequest, "bad_view", "view must be empty or summary")
		return
	}
	// One unpaginated LIST, served from the API server's watch cache.
	var vessels poseidonv1alpha1.VesselList
	lctx, done := h.phase(ctx, feedSessions, "vessels")
	err := h.k8s.List(lctx, &vessels, client.InNamespace(h.namespace))
	done()
	if err != nil {
		slog.ErrorContext(ctx, "failed to list vessels", "error", err)
		http.Error(w, "failed to list sessions", http.StatusInternalServerError)
		return
	}
	if h.listFromDB(w, r, vessels.Items, summary) {
		return
	}
	msg := "session list requires the database"
	if summary {
		msg = "session summaries need the database"
	}
	moduleapi.WriteError(w, http.StatusServiceUnavailable, "unavailable", msg)
}

// listFromDB serves the lister's cards or, failing that, the core feed. It returns
// false, having written nothing, when the database cannot answer.
func (h *sessionsHandler) listFromDB(w http.ResponseWriter, r *http.Request, crs []poseidonv1alpha1.Vessel, summary bool) bool {
	ctx := r.Context()
	mctx, done := h.phase(ctx, feedSessions, "membership")
	live, err := h.liveVessels(mctx, crs)
	done()
	if err != nil {
		slog.ErrorContext(ctx, "sessions: read featured vessels failed", "error", err)
		return false
	}
	byName := make(map[string]*poseidonv1alpha1.Vessel, len(crs))
	for i := range crs {
		byName[crs[i].Name] = &crs[i]
	}
	v := viewerFrom(ctx)
	q := r.URL.Query()
	if lister, ok := h.ext.Lister(); ok && h.opensModule(ctx, v.UserID, lister.Module) {
		query := moduleapi.SessionQuery{Viewer: v, Assignee: q.Get("assignee"), Live: h.ownedLive(live, lister.Module)}
		lctx, done := h.phase(ctx, feedSessions, "lister")
		refs, ok := h.runLister(moduleapi.WithViewer(lctx, v), lister, query)
		var rows []*row
		if ok {
			rows = h.refRows(lctx, lister.Module, refs, byName)
		}
		done()
		if ok {
			h.writeSessionRows(w, r, v, rows, summary)
			return true
		}
	}
	// Core feed: every tracked vessel plus every non-conversation vessel, unpaged.
	assignee := q.Get("assignee")
	rows := make([]*row, 0, len(live))
	for _, lv := range live {
		if (!lv.Tracked && lv.Conversation) || (assignee != "" && lv.OwnerID != assignee) {
			continue
		}
		rows = append(rows, liveRow(byName[lv.Name], false))
	}
	h.writeSessionRows(w, r, v, rows, summary)
	return true
}

func filterRows(rows []*row, r *http.Request) []*row {
	phase := r.URL.Query().Get("phase")
	filtered := rows[:0]
	for _, c := range rows {
		if phase == "" || c.resp.Phase == phase {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

func (h *sessionsHandler) writeSessionRows(w http.ResponseWriter, r *http.Request, v moduleapi.Viewer, rows []*row, summary bool) {
	filtered := filterRows(rows, r)
	h.render(r.Context(), v, filtered, renderOpts{
		CardOptions: moduleapi.CardOptions{WorkRecord: true, Pending: true, HasChat: true},
		summary:     summary,
		feed:        feedSessions,
	})
	sortNewestFirst(filtered)
	resp := make([]sessionResponse, 0, len(filtered))
	for _, c := range filtered {
		resp = append(resp, c.resp)
	}
	_, done := h.phase(r.Context(), feedSessions, "encode")
	writeSessionList(w, sessionListResponse{Items: resp})
	done()
}

func sortNewestFirst(rows []*row) {
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].created.Equal(rows[j].created) {
			return rows[i].created.After(rows[j].created)
		}
		return rows[i].resp.Name < rows[j].resp.Name
	})
}

// liveVessels describes the listed CRs for the session point, every annotation kept.
func (d *deps) liveVessels(ctx context.Context, crs []poseidonv1alpha1.Vessel) ([]moduleapi.LiveVessel, error) {
	var tracked map[string]bool
	names := make([]string, 0, len(crs))
	for i := range crs {
		names = append(names, crs[i].Name)
	}
	var err error
	tracked, err = d.items.TrackedVesselNames(ctx, names)
	if err != nil {
		return nil, err
	}
	out := make([]moduleapi.LiveVessel, 0, len(crs))
	for i := range crs {
		v := &crs[i]
		out = append(out, moduleapi.LiveVessel{
			Name: v.Name, OwnerID: v.Spec.OwnerID, Created: v.ReadCreationTime(),
			Conversation: chatsession.IsConversation(v.Annotations), Tracked: tracked[v.Name],
			Annotations: v.Annotations,
		})
	}
	return out, nil
}

// ownedLive narrows each live vessel's annotations to the keys module owns.
func (d *deps) ownedLive(live []moduleapi.LiveVessel, module string) []moduleapi.LiveVessel {
	owned := d.ext.Owned(module)
	out := make([]moduleapi.LiveVessel, len(live))
	for i, lv := range live {
		out[i] = lv
		out[i].Annotations = nil
		for _, k := range owned {
			if val, ok := lv.Annotations[k]; ok {
				if out[i].Annotations == nil {
					out[i].Annotations = map[string]string{}
				}
				out[i].Annotations[k] = val
			}
		}
	}
	return out
}

const sessionContributionTimeout = 3 * time.Second

func (d *deps) runLister(ctx context.Context, l extpoints.NamedLister, q moduleapi.SessionQuery) ([]moduleapi.CardRef, bool) {
	type listerOut struct {
		refs []moduleapi.CardRef
		ok   bool
	}
	start := time.Now()
	out, timedOut, err := runHookWithTimeout(ctx, sessionContributionTimeout, func(lctx context.Context) (listerOut, error) {
		refs, ok := l.Lister.List(lctx, q)
		if !ok && lctx.Err() != nil {
			return listerOut{}, lctx.Err()
		}
		return listerOut{refs: refs, ok: ok}, nil
	})
	if err != nil || timedOut {
		outcome := obs.HookError
		if timedOut {
			slog.WarnContext(ctx, "sessions: lister timed out; serving the core feed", "module", l.Module)
			outcome = obs.HookTimeout
		} else {
			slog.ErrorContext(ctx, "sessions: lister failed; serving the core feed", "module", l.Module, "err", err)
		}
		d.ext.Metrics().RecordModuleHook(ctx, l.Module, "lister", outcome, time.Since(start))
		return nil, false
	}
	outcome := obs.HookOK
	if !out.ok {
		outcome = obs.HookError
	}
	d.ext.Metrics().RecordModuleHook(ctx, l.Module, "lister", outcome, time.Since(start))
	return out.refs, out.ok
}

// refRows turns module's card refs into rows. A ref to a vessel not listed is dropped,
// and so is a record key module's overlays did not declare.
func (d *deps) refRows(ctx context.Context, module string, refs []moduleapi.CardRef, live map[string]*poseidonv1alpha1.Vessel) []*row {
	rows := make([]*row, 0, len(refs))
	for _, ref := range refs {
		switch {
		case ref.Record != nil:
			rows = append(rows, recordRow(d.ownRecord(ctx, module, ref.Record), false))
		case live[ref.Vessel] != nil:
			rows = append(rows, liveRow(live[ref.Vessel], false))
		default:
			slog.WarnContext(ctx, "sessions: dropping a card for a vessel that is not live", "module", module, "vessel", ref.Vessel)
		}
	}
	return rows
}

func (d *deps) ownRecord(ctx context.Context, module string, rec *moduleapi.RecordCard) *moduleapi.RecordCard {
	for k := range rec.Extra {
		if d.ext.KeyOwner(k) != module {
			slog.WarnContext(ctx, "sessions: dropping a record key its module's overlays do not declare", "module", module, "key", k)
			out := *rec
			out.Extra = map[string]any{}
			for k, v := range rec.Extra {
				if d.ext.KeyOwner(k) == module {
					out.Extra[k] = v
				}
			}
			return &out
		}
	}
	return rec
}

// dispatchAction serves POST /api/sessions/{id}/<verb> for a registered session action,
// and answers every other method or verb the way the mux did before actions existed.
func (h *sessionsHandler) dispatchAction(w http.ResponseWriter, r *http.Request, id, verb string) {
	if allow, ok := h.coreVerbs[verb]; ok {
		// Reached only with a method core's own route for the verb does not take.
		w.Header().Set("Allow", allow)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	route, ok := h.ext.Action(verb)
	switch {
	case !ok:
		http.NotFound(w, r)
	case route.Off != "":
		status := http.StatusNotFound
		if route.Off == extpoints.CodeUnavailable {
			status = http.StatusServiceUnavailable
		}
		moduleapi.WriteJSONStatus(w, status, map[string]string{"error": route.Off, "module": route.Module})
	case route.Handle == nil:
		http.NotFound(w, r)
	case !h.opensModule(r.Context(), callerID(r), route.Module):
		moduleapi.WritePermissionDenied(w, moduleapi.ViewPermissionOf(route.Module))
	case r.Method != http.MethodPost:
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		ctx := moduleapi.WithViewer(r.Context(), viewerFrom(r.Context()))
		var canWrite bool
		if route.Ungated {
			g, _, err := h.access.Vessel(ctx, callerID(r), id)
			if err != nil {
				slog.ErrorContext(ctx, "access: vessel check failed", "vessel", id, "err", err)
				writeJSONError(w, http.StatusInternalServerError, "internal", "failed to check access")
				return
			}
			canWrite = g.Writes()
		} else if g, hasGrant := r.Context().Value(grantKey{}).(access.Grant); hasGrant {
			canWrite = g.Writes()
		}
		route.Handle(w, r.WithContext(moduleapi.WithCanWriteVessel(ctx, canWrite)), id)
	}
}
