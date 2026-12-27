package vesselbridge

import (
	"context"
	"log/slog"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Watcher is an informer on Vessels that tells core when a vessel is hosted, stops or goes.
// Each hook may be nil.
type Watcher struct {
	log *slog.Logger
	// Hosted runs for each vessel the informer adds, its boot replay included.
	Hosted func(ctx context.Context, v *poseidonv1alpha1.Vessel)
	// Stopped runs for each event of a sleeping or failed vessel, and for each delete.
	Stopped func(ctx context.Context, vessel string)
	// Gone runs for each deleted vessel.
	Gone func(ctx context.Context, vessel string)
	// Synced runs once the first sync is done, with every vessel present, for what went
	// while no gateway watched.
	Synced func(ctx context.Context, present []string)
	// Changed runs for every added or updated vessel.
	Changed func(ctx context.Context, v *poseidonv1alpha1.Vessel)

	// latest is the informer's store, which moves ahead of a handler still working through a backlog.
	latest client.Reader
}

// NewWatcher builds a watcher logging to log.
func NewWatcher(log *slog.Logger) *Watcher {
	if log == nil {
		log = slog.Default()
	}
	return &Watcher{log: log}
}

// Start runs the informer in namespaces until ctx ends.
func (p *Watcher) Start(ctx context.Context, cfg *rest.Config, scheme *runtime.Scheme, namespaces []string) error {
	watched := make(map[string]cache.Config, len(namespaces))
	for _, ns := range namespaces {
		watched[ns] = cache.Config{}
	}
	c, err := cache.New(cfg, cache.Options{
		Scheme:            scheme,
		DefaultNamespaces: watched,
	})
	if err != nil {
		return err
	}
	informer, err := c.GetInformer(ctx, &poseidonv1alpha1.Vessel{})
	if err != nil {
		return err
	}
	p.latest = c
	if _, err := informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			p.hosted(ctx, obj)
			p.seen(ctx, obj)
		},
		UpdateFunc: func(_, obj any) { p.seen(ctx, obj) },
		DeleteFunc: func(obj any) { p.deleted(ctx, obj) },
	}); err != nil {
		return err
	}
	if p.Synced != nil {
		go p.synced(ctx, c)
	}
	p.log.Info("vessel watcher started", "namespaces", namespaces)
	return c.Start(ctx) // blocks until ctx done
}

func (p *Watcher) synced(ctx context.Context, c cache.Cache) {
	if !c.WaitForCacheSync(ctx) {
		return
	}
	var list poseidonv1alpha1.VesselList
	if err := c.List(ctx, &list); err != nil {
		p.log.WarnContext(ctx, "vessel watcher: list after sync failed", "error", err)
		return
	}
	present := make([]string, 0, len(list.Items))
	for i := range list.Items {
		present = append(present, list.Items[i].Name)
	}
	p.Synced(ctx, present)
}

func (p *Watcher) hosted(ctx context.Context, obj any) {
	v, ok := obj.(*poseidonv1alpha1.Vessel)
	if !ok || p.Hosted == nil {
		return
	}
	hookCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	p.Hosted(hookCtx, v)
}

// seen tells the stop hooks again on every event of a sleeping or failed vessel.
func (p *Watcher) seen(ctx context.Context, obj any) {
	v, ok := obj.(*poseidonv1alpha1.Vessel)
	if !ok {
		return
	}
	if p.Changed != nil {
		changedCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		p.Changed(changedCtx, v)
		cancel()
	}
	switch v.Status.Phase {
	case poseidonv1alpha1.VesselPhaseSleeping, poseidonv1alpha1.VesselPhaseFailed:
		if p.superseded(ctx, v) {
			return
		}
		stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		p.stopped(stopCtx, v.Name)
	}
}

// superseded reports whether the store already holds a newer v. A boot replay can reach a vessel's
// Sleeping snapshot after it woke and fetched new GitHub tokens; its own later event follows.
func (p *Watcher) superseded(ctx context.Context, v *poseidonv1alpha1.Vessel) bool {
	if p.latest == nil {
		return false
	}
	var cur poseidonv1alpha1.Vessel
	if err := p.latest.Get(ctx, client.ObjectKeyFromObject(v), &cur); err != nil {
		return false
	}
	if cur.ResourceVersion == v.ResourceVersion {
		return false
	}
	p.log.InfoContext(ctx, "vessel watcher: stale stop event skipped", "vessel", v.Name,
		"phase", v.Status.Phase, "currentPhase", cur.Status.Phase)
	return true
}

// deleted handles an informer delete event: the CR is gone, whatever phase it last reported.
func (p *Watcher) deleted(ctx context.Context, obj any) {
	if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	v, ok := obj.(*poseidonv1alpha1.Vessel)
	if !ok {
		return
	}
	stopCtx, stopCancel := context.WithTimeout(ctx, 5*time.Second)
	p.stopped(stopCtx, v.Name)
	stopCancel()
	if p.Gone != nil {
		goneCtx, goneCancel := context.WithTimeout(ctx, 5*time.Second)
		defer goneCancel()
		p.Gone(goneCtx, v.Name)
	}
}

func (p *Watcher) stopped(ctx context.Context, vessel string) {
	if p.Stopped != nil {
		p.Stopped(ctx, vessel)
	}
}
