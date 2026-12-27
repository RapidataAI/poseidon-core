package packs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// ArchiveCache holds built revision tarballs; revisions are immutable, so a key never changes.
type ArchiveCache interface {
	Get(ctx context.Context, key string) ([]byte, error) // nil, nil on a miss
	Put(ctx context.Context, key string, b []byte) error
}

// BlobCache is the production ArchiveCache, backed by any blobstore.Store.
type BlobCache struct {
	s blobstore.Store

	mu    sync.Mutex
	known map[string]struct{}
}

// NewBlobCache caches into s.
func NewBlobCache(s blobstore.Store) *BlobCache {
	return &BlobCache{s: s, known: map[string]struct{}{}}
}

// maxKnownArchives bounds the keys BlobCache remembers it holds; past it the memory starts over.
const maxKnownArchives = 4096

// Get reads a key it has not seen held only after Attrs finds it: a read of an absent object fails its span.
func (c *BlobCache) Get(ctx context.Context, key string) ([]byte, error) {
	if !c.isKnown(key) {
		if _, err := c.s.Attrs(ctx, key); errors.Is(err, blobstore.ErrNotFound) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
	}
	r, err := c.s.Open(ctx, key, 0, -1)
	if errors.Is(err, blobstore.ErrNotFound) {
		c.forget(key)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(io.LimitReader(r, packs.MaxBundleBytes))
	if err == nil {
		c.remember(key)
	}
	return b, err
}

func (c *BlobCache) isKnown(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.known[key]
	return ok
}

func (c *BlobCache) remember(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.known) >= maxKnownArchives {
		c.known = map[string]struct{}{}
	}
	c.known[key] = struct{}{}
}

func (c *BlobCache) forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.known, key)
}

func (c *BlobCache) Put(ctx context.Context, key string, b []byte) error {
	_, err := c.s.Put(ctx, key, bytes.NewReader(b), blobstore.PutOptions{ContentType: "application/gzip"})
	if err == nil {
		c.remember(key)
	}
	return err
}
