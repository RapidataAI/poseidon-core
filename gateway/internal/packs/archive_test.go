package packs

import (
	"context"
	"io"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
)

type countingStore struct {
	blobstore.Store
	opens int
}

func (s *countingStore) Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	s.opens++
	return s.Store.Open(ctx, key, offset, length)
}

// A miss never reads the object, so an absent bundle costs no failed read.
func TestBlobCacheMissReadsNothing(t *testing.T) {
	ctx := context.Background()
	store := &countingStore{Store: blobstore.NewMemory()}
	c := NewBlobCache(store)
	if b, err := c.Get(ctx, "bundles/a.tar.gz"); b != nil || err != nil || store.opens != 0 {
		t.Fatalf("miss = %q, %v after %d opens", b, err, store.opens)
	}
	if err := c.Put(ctx, "bundles/a.tar.gz", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if b, err := NewBlobCache(store).Get(ctx, "bundles/a.tar.gz"); string(b) != "x" || err != nil {
		t.Fatalf("hit = %q, %v", b, err)
	}
}
