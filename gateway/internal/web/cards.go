package web

import (
	"context"
	"sync"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// sessionResponseFromDB is one session's card from its CR, work record, pending items and
// overlays: what getSession and every mutation reply answer.
func (d *deps) sessionResponseFromDB(ctx context.Context, v *poseidonv1alpha1.Vessel) sessionResponse {
	return d.cardFor(ctx, viewerFrom(ctx), v)
}

// cardFor is sessionResponseFromDB as viewer sees it. The pod's readiness, the row, the logins and
// the packs header come from separate stores and modules, so they are read side by side.
func (d *deps) cardFor(ctx context.Context, viewer moduleapi.Viewer, v *poseidonv1alpha1.Vessel) sessionResponse {
	var (
		ready   bool
		logins  []moduleapi.Login
		hdr     packs.Header
		updates []packs.Update
		wg      sync.WaitGroup
	)
	wg.Go(func() { ready = d.isPodReady(ctx, v.Status.PodName) })
	wg.Go(func() { logins = d.logins(ctx, viewer, v) })
	if d.packCatalog != nil {
		wg.Go(func() { hdr = d.packCatalog.HeaderFor(ctx, d.members, v.Spec.Snapshot) })
		wg.Go(func() {
			fresh := d.packs.ResolveOrUnpinned(ctx, v.Spec.OwnerID)
			updates = append(packs.Diff(v.Spec.Snapshot, fresh), d.restartUpdates(ctx, viewer, v, fresh)...)
		})
	}
	r := liveRow(v, false)
	d.render(ctx, viewer, []*row{r}, renderOpts{CardOptions: moduleapi.CardOptions{WorkRecord: true, Pending: true}, card: true})
	wg.Wait()
	resp := r.resp
	resp.Ready = ready
	resp.Logins, resp.CredentialStale = logins, vesselspec.CredentialStale(v)
	if d.packCatalog != nil {
		hdr.Updates = updates
		resp.Packs = &hdr
	}
	return resp
}

// sessionResponseFromRecord is the card of a vessel whose CR retention reaped, from its
// work record alone, so a long-idle chat stays completable.
func (d *deps) sessionResponseFromRecord(ctx context.Context, name string) sessionResponse {
	r := &row{resp: sessionResponse{Name: name}}
	d.render(ctx, viewerFrom(ctx), []*row{r}, renderOpts{CardOptions: moduleapi.CardOptions{WorkRecord: true}})
	return r.resp
}

// crOnlyResponse renders a reply from the CR alone, as the chat verbs answer: no work
// record, and overlays see only the vessel's annotations.
func (d *deps) crOnlyResponse(ctx context.Context, v *poseidonv1alpha1.Vessel, ready bool) sessionResponse {
	r := liveRow(v, ready)
	d.render(ctx, viewerFrom(ctx), []*row{r}, renderOpts{crOnly: true})
	return r.resp
}

// workStateForStatus is a feature's status as a work-state; cancelled, a soft-deleted
// archive, shows as done.
func workStateForStatus(status string) string {
	switch status {
	case "cancelled":
		return string(moduleapi.WorkDone)
	default:
		return status
	}
}
