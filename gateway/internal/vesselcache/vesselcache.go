// Package vesselcache serves Vessel lists in the sessions namespace from an informer, so a
// dashboard poll does not decode every Vessel CR from the API server.
package vesselcache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Client is a direct client whose Vessel lists in one namespace read the informer. Gets
// stay direct: a get-modify-update must not start from a stale copy.
type Client struct {
	client.Client
	cache     client.Reader
	namespace string
	stop      context.CancelFunc
}

// Wrap routes direct's label-only Vessel lists in namespace to cached.
func Wrap(direct client.Client, cached client.Reader, namespace string) Client {
	return Client{Client: direct, cache: cached, namespace: namespace}
}

const syncTimeout = 2 * time.Minute

// New starts a Vessel informer on namespace, running until ctx ends, and returns once it
// has synced.
func New(ctx context.Context, cfg *rest.Config, scheme *runtime.Scheme, direct client.Client, namespace string) (Client, error) {
	c, err := cache.New(cfg, cache.Options{
		Scheme:                      scheme,
		DefaultNamespaces:           map[string]cache.Config{namespace: {}},
		DefaultTransform:            cache.TransformStripManagedFields(),
		ReaderFailOnMissingInformer: true,
	})
	if err != nil {
		return Client{}, fmt.Errorf("build vessel cache: %w", err)
	}
	if _, err := c.GetInformer(ctx, &poseidonv1alpha1.Vessel{}); err != nil {
		return Client{}, fmt.Errorf("start vessel informer: %w", err)
	}
	runCtx, stop := context.WithCancel(ctx)
	started := make(chan error, 1)
	go func() { started <- c.Start(runCtx) }()
	syncCtx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	if !c.WaitForCacheSync(syncCtx) {
		stop()
		select {
		case err := <-started:
			return Client{}, fmt.Errorf("vessel cache stopped before sync: %w", err)
		default:
			return Client{}, errors.New("vessel cache did not sync")
		}
	}
	return Client{Client: direct, cache: c, namespace: namespace, stop: stop}, nil
}

// Stop ends the informer.
func (c Client) Stop() {
	if c.stop != nil {
		c.stop()
	}
}

// CachedReader returns the informer cache reader for read-only hot paths.
func (c Client) CachedReader() client.Reader { return c.cache }

// Reader is for read-only paths that may lag a write by the informer's delay: a Vessel Get in the
// namespace reads the informer, and one it has not seen yet (just created) reads the API server.
func (c Client) Reader() client.Reader { return readThrough{c} }

type readThrough struct{ c Client }

func (r readThrough) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*poseidonv1alpha1.Vessel); ok && r.c.cache != nil && key.Namespace == r.c.namespace {
		if err := r.c.cache.Get(ctx, key, obj, opts...); err == nil {
			return nil
		}
	}
	return r.c.Get(ctx, key, obj, opts...)
}

func (r readThrough) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return r.c.List(ctx, list, opts...)
}

func (c Client) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*poseidonv1alpha1.VesselList); ok {
		lo := (&client.ListOptions{}).ApplyOptions(opts)
		// The informer has no field indexes and does not page.
		if lo.Namespace == c.namespace && lo.FieldSelector == nil && lo.Limit == 0 && lo.Continue == "" {
			return c.cache.List(ctx, list, opts...)
		}
	}
	return c.Client.List(ctx, list, opts...)
}
