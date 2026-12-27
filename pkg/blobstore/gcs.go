package blobstore

import (
	"context"
	"errors"
	"io"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
)

// GCS is a Store on one Google Cloud Storage bucket.
type GCS struct {
	client    *storage.Client
	bucket    *storage.BucketHandle
	chunkSize int
}

// NewGCS authenticates with Application Default Credentials: on GKE, the pod's Workload Identity.
func NewGCS(ctx context.Context, bucket string, chunkSize int) (*GCS, error) {
	c, err := storage.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	return &GCS{client: c, bucket: c.Bucket(bucket), chunkSize: chunkSize}, nil
}

// Close releases the client.
func (g *GCS) Close() error { return g.client.Close() }

// Put implements Store.
func (g *GCS) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Attrs, error) {
	// Closing a writer commits what it holds: a failed read cancels its context first.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := g.bucket.Object(key).NewWriter(ctx)
	if g.chunkSize > 0 {
		w.ChunkSize = g.chunkSize
	}
	w.ContentType = opts.ContentType
	w.Metadata = opts.Metadata
	n, err := io.Copy(w, r)
	if err != nil {
		cancel()
		_ = w.Close()
		return Attrs{}, err
	}
	if err := w.Close(); err != nil {
		return Attrs{}, err
	}
	a := gcsAttrs(key, w.Attrs())
	a.Size = n
	return a, nil
}

// Open implements Store.
func (g *GCS) Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	rd, err := g.bucket.Object(key).NewRangeReader(ctx, offset, length)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, ErrNotFound
	}
	return rd, err
}

// Attrs implements Store. It lists the one key rather than reading it: a read of an absent object
// fails its trace span, and callers ask about objects that may not exist yet on every first boot.
func (g *GCS) Attrs(ctx context.Context, key string) (Attrs, error) {
	it := g.bucket.Objects(ctx, &storage.Query{StartOffset: key, EndOffset: key + "\x00"})
	a, err := it.Next()
	if errors.Is(err, iterator.Done) || (err == nil && a.Name != key) {
		return Attrs{}, ErrNotFound
	}
	if err != nil {
		return Attrs{}, err
	}
	return gcsAttrs(key, a), nil
}

// Delete implements Store.
func (g *GCS) Delete(ctx context.Context, key string) error {
	err := g.bucket.Object(key).Delete(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil
	}
	return err
}

// List implements Store.
func (g *GCS) List(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	q := &storage.Query{Prefix: prefix, StartOffset: startAfter}
	if err := q.SetAttrSelection([]string{"Name"}); err != nil {
		return nil, err
	}
	it := g.bucket.Objects(ctx, q)
	var keys []string
	for len(keys) < limit {
		a, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		// StartOffset is inclusive.
		if a.Name == startAfter {
			continue
		}
		keys = append(keys, a.Name)
	}
	return keys, nil
}

func gcsAttrs(key string, a *storage.ObjectAttrs) Attrs {
	return Attrs{
		Key: key, Size: a.Size, ContentType: a.ContentType, Metadata: a.Metadata, Updated: a.Updated,
	}
}
