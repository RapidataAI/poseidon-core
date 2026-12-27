package inbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// DefaultSourceTimeout bounds each registered source per request.
const DefaultSourceTimeout = 2 * time.Second

// Config wires a Service. Every store may be nil or disabled: the buckets it backs are
// then empty, never an error, so the Inbox renders what it can rather than going dark.
type Config struct {
	K8s       client.Client
	Namespace string
	// Items backs approvals, blocked and draft PRs (the work record's PRs and proposal).
	Items *productitems.Store
	// DraftPRs places a draft PR whose card may be stale (VCSProvider.ResolvePRs); nil
	// trusts the work record.
	DraftPRs moduleapi.PRResolver
	// Sources are the registered buckets; nil serves core's five alone.
	Sources *Registry
	Metrics *obs.GatewayMetrics
	// SourceTimeout bounds each registered source; 0 is DefaultSourceTimeout.
	SourceTimeout time.Duration
	// Opens says whether the reader may open a module's pages; a module's bucket they may not stays empty,
	// and without Opens every module's does.
	Opens func(ctx context.Context, userID, module string) bool
}

// Service builds a person's Inbox for the dashboard.
type Service struct {
	k8s       client.Client
	namespace string
	items     *productitems.Store
	drafts    moduleapi.PRResolver
	sources   *Registry
	metrics   *obs.GatewayMetrics
	timeout   time.Duration
	opens     func(ctx context.Context, userID, module string) bool
}

// New builds a Service from cfg.
func New(cfg Config) *Service {
	timeout := cfg.SourceTimeout
	if timeout <= 0 {
		timeout = DefaultSourceTimeout
	}
	return &Service{
		k8s: cfg.K8s, namespace: cfg.Namespace, items: cfg.Items, drafts: cfg.DraftPRs,
		sources: cfg.Sources, metrics: cfg.Metrics, timeout: timeout, opens: cfg.Opens,
	}
}

// For produces the prioritised Inbox for owner (a users.id), as viewer asked for it. The registered
// sources run beside core's own reads.
func (b *Service) For(ctx context.Context, owner string, viewer moduleapi.Viewer) Response {
	owner = strings.TrimSpace(owner)
	var crs poseidonv1alpha1.VesselList
	if b.k8s != nil {
		if err := b.k8s.List(ctx, &crs, client.InNamespace(b.namespace)); err != nil {
			slog.ErrorContext(ctx, "inbox: failed to list vessels", "error", err)
		}
	}
	req := moduleapi.InboxRequest{Owner: owner, Viewer: viewer, Vessels: make([]moduleapi.InboxVessel, 0, len(crs.Items))}
	for i := range crs.Items {
		v := &crs.Items[i]
		req.Vessels = append(req.Vessels, moduleapi.InboxVessel{Name: v.Name, OwnerID: v.Spec.OwnerID, Title: v.DisplayTitle(),
			Created: v.ReadCreationTime()})
	}
	registered := b.startSources(ctx, req)

	vessels := b.gather(ctx, owner, &crs)
	buckets := build(owner, vessels, b.signedOffDrafts(ctx, vessels))
	buckets.registered = registered()
	return Response{Owner: owner, Buckets: buckets, Counts: counts(buckets)}
}

// startSources runs every registered source concurrently; the returned func waits for
// them all, each bounded by the source timeout.
func (b *Service) startSources(ctx context.Context, req moduleapi.InboxRequest) func() []filled {
	regs := b.sources.snapshot()
	out := make([]filled, len(regs))
	var wg sync.WaitGroup
	for i, r := range regs {
		out[i].bucket = r.bucket
		if r.owner != OwnerCore && (b.opens == nil || !b.opens(ctx, req.Viewer.UserID, r.owner)) {
			continue
		}
		reqCopy := req
		reqCopy.Vessels = slices.Clone(req.Vessels)
		wg.Go(func() { out[i].items, out[i].raw = b.runSource(ctx, r, reqCopy) })
	}
	return func() []filled {
		wg.Wait()
		return out
	}
}

type sourceResult struct {
	items []Item
	raw   json.RawMessage
	err   error
}

// runSource calls one source under its deadline, stamps Kind on a cloned slice, and pre-marshals
// the bucket inside the recovery boundary so an unencodable Extra or panicking marshaler nulls only
// this module's bucket.
func (b *Service) runSource(ctx context.Context, r registered, req moduleapi.InboxRequest) ([]Item, json.RawMessage) {
	sctx, cancel := context.WithTimeout(moduleapi.WithViewer(ctx, req.Viewer), b.timeout)
	defer cancel()
	start := time.Now()
	done := make(chan sourceResult, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- sourceResult{err: fmt.Errorf("panic: %v", p)}
			}
		}()
		items, err := r.src.Items(sctx, req)
		if err != nil {
			done <- sourceResult{err: err}
			return
		}
		var cloned []Item
		if items != nil {
			cloned = make([]Item, len(items))
			copy(cloned, items)
			for i := range cloned {
				cloned[i].Kind = r.bucket.Kind
			}
		}
		raw, merr := json.Marshal(cloned)
		if merr != nil {
			done <- sourceResult{err: fmt.Errorf("marshal inbox items: %w", merr)}
			return
		}
		done <- sourceResult{items: cloned, raw: raw}
	}()
	var res sourceResult
	outcome := obs.HookOK
	select {
	case res = <-done:
		if res.err != nil {
			if sctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
				outcome = obs.HookTimeout
			} else {
				outcome = obs.HookError
			}
		}
	case <-sctx.Done():
		res = sourceResult{err: sctx.Err()}
		if sctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			outcome = obs.HookTimeout
		} else {
			outcome = obs.HookError
		}
	}
	b.metrics.RecordModuleHook(ctx, r.owner, "inbox", outcome, time.Since(start))
	if res.err != nil {
		slog.WarnContext(ctx, "inbox: a bucket's source failed; serving it empty",
			"module", r.owner, "bucket", r.bucket.Key, "error", res.err)
		return nil, json.RawMessage("null")
	}
	return res.items, res.raw
}
