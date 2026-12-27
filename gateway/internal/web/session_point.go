package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/attention"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// CoreSessions is core's session list and card as modhost hands them to one module:
// what moduleapi.SessionPoint serves beyond registration.
type CoreSessions struct{ d *deps }

// CoreSessions is core's half of every module's Sessions().
func (h *Handler) CoreSessions() CoreSessions { return CoreSessions{h.deps} }

// Live lists the live vessels with every annotation; modhost narrows them per module.
func (c CoreSessions) Live(ctx context.Context) ([]moduleapi.LiveVessel, error) {
	var vessels poseidonv1alpha1.VesselList
	if err := c.d.k8s.List(ctx, &vessels, client.InNamespace(c.d.namespace)); err != nil {
		return nil, err
	}
	return c.d.liveVessels(ctx, vessels.Items)
}

// Cards renders module's refs in order, as v sees them. A vessel ref whose CR is gone
// renders from its name and work record alone.
func (c CoreSessions) Cards(ctx context.Context, module string, v moduleapi.Viewer, refs []moduleapi.CardRef, o moduleapi.CardOptions) ([]moduleapi.SessionCard, error) {
	live := map[string]*poseidonv1alpha1.Vessel{}
	for _, ref := range refs {
		if ref.Record == nil && ref.Vessel != "" {
			var vessels poseidonv1alpha1.VesselList
			if err := c.d.k8s.List(ctx, &vessels, client.InNamespace(c.d.namespace)); err != nil {
				return nil, err
			}
			for i := range vessels.Items {
				live[vessels.Items[i].Name] = &vessels.Items[i]
			}
			break
		}
	}
	rows := make([]*row, 0, len(refs))
	for _, ref := range refs {
		switch {
		case ref.Record != nil:
			rows = append(rows, recordRow(c.d.ownRecord(ctx, module, ref.Record), o.RecordItemIDs))
		case live[ref.Vessel] != nil:
			rows = append(rows, liveRow(live[ref.Vessel], false))
		case ref.Vessel != "":
			rows = append(rows, &row{resp: sessionResponse{Name: ref.Vessel}})
		default:
			return nil, fmt.Errorf("a card ref names neither a vessel nor a record")
		}
	}
	c.d.render(ctx, v, rows, renderOpts{CardOptions: o})
	out := make([]moduleapi.SessionCard, 0, len(rows))
	for _, r := range rows {
		raw, err := r.resp.MarshalJSON()
		if err != nil {
			return nil, err
		}
		card := moduleapi.SessionCard{
			Name: r.resp.Name, ItemID: firstNonEmptyStr(r.resp.ItemID, r.itemID), Phase: r.resp.Phase, Mode: r.resp.Mode,
			WorkState: r.resp.WorkState, Title: r.resp.Summary, OwnerID: r.resp.OwnerID, OwnerEmail: r.resp.OwnerEmail, OwnerName: r.resp.OwnerName,
			CreatedAt: r.created, NeedsYou: c.d.needsYou(r), JSON: raw,
		}
		for _, pr := range r.resp.PRs {
			card.PRs = append(card.PRs, moduleapi.PR{Repo: pr.Repo, Number: pr.Number, State: pr.State, URL: pr.URL})
		}
		out = append(out, card)
	}
	return out, nil
}

// needsYou is core's inbox rule for a card: a question waits on its owner, a Pending overlay
// holds a write or words a non-empty ask, or the session is blocked (failed, or every PR closed unmerged).
func (d *deps) needsYou(r *row) bool {
	if r.live != nil {
		if waiting, _, _ := ownerWaiting(r.live); waiting {
			return true
		}
	}
	for _, ov := range d.ext.Overlays() {
		if !ov.Overlay.Pending {
			continue
		}
		for _, k := range ov.Overlay.Keys {
			v := r.resp.extra[k]
			if !held(v) {
				continue
			}
			if ov.Overlay.Asks == nil || askText(ov.Overlay.Asks, k, v) != "" {
				return true
			}
		}
	}
	prs := make([]attention.PR, 0, len(r.resp.PRs))
	for _, pr := range r.resp.PRs {
		prs = append(prs, attention.PR{Repo: pr.Repo, Number: pr.Number, State: pr.State})
	}
	_, blocked := attention.OpenBlock(r.resp.Phase, prs, r.resp.BlockDismissed)
	return blocked
}

// Card is GET /api/sessions/{vessel}'s body, as v sees it.
func (c CoreSessions) Card(ctx context.Context, v moduleapi.Viewer, vessel string) (json.RawMessage, error) {
	var cr poseidonv1alpha1.Vessel
	if err := c.d.k8s.Get(ctx, client.ObjectKey{Namespace: c.d.namespace, Name: vessel}, &cr); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, moduleapi.ErrVesselNotFound
		}
		return nil, err
	}
	return json.Marshal(c.d.cardFor(ctx, v, &cr))
}

// SetAnnotation sets (nil: deletes) one annotation on a live vessel with a merge patch
// and returns its card. modhost checks the calling module owns key.
func (c CoreSessions) SetAnnotation(ctx context.Context, v moduleapi.Viewer, vessel, key string, value *string) (json.RawMessage, error) {
	var cr poseidonv1alpha1.Vessel
	if err := c.d.k8s.Get(ctx, client.ObjectKey{Namespace: c.d.namespace, Name: vessel}, &cr); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, moduleapi.ErrVesselNotFound
		}
		return nil, err
	}
	patched := cr.DeepCopy()
	if value == nil {
		delete(patched.Annotations, key)
	} else {
		if patched.Annotations == nil {
			patched.Annotations = map[string]string{}
		}
		patched.Annotations[key] = *value
	}
	if err := c.d.k8s.Patch(ctx, patched, client.MergeFrom(&cr)); err != nil {
		slog.ErrorContext(ctx, "sessions: set annotation failed", "vessel", vessel, "key", key, "error", err)
		return nil, err
	}
	return json.Marshal(c.d.cardFor(ctx, v, patched))
}

// Delete ends vessel as the dashboard's delete does, for its owner or an admin; a vessel already
// gone is nil.
func (c CoreSessions) Delete(ctx context.Context, v moduleapi.Viewer, vessel string) error {
	g, found, err := c.d.access.Vessel(ctx, v.UserID, vessel)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if !g.Manages() {
		return moduleapi.ErrNotSessionOwner
	}
	if c.d.maintenance != nil {
		if err := c.d.maintenance.Check(ctx, v.UserID); err != nil {
			return &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "maintenance", Message: err.Error()}
		}
	}
	_, err = c.d.endSession(ctx, vessel)
	return err
}
