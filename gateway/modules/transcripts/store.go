package transcripts

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/genstore"
)

// ErrNotFound is an object the bucket does not hold.
var ErrNotFound = errors.New("transcripts: object not found")

// Object is what the handlers read of a stored object.
type Object struct {
	Size     int64
	Updated  time.Time
	Metadata map[string]string
}

// Store is the bucket as the handlers use it; tests substitute a fake.
type Store interface {
	// Put replaces key with r's bytes. An error reading r leaves the previous object in place.
	Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error)
	// Attrs returns key's metadata, ErrNotFound when absent.
	Attrs(ctx context.Context, key string) (Object, error)
	// Open reads key, ErrNotFound when absent; the caller closes it.
	Open(ctx context.Context, key string) (io.ReadCloser, error)
}

// openIfExists opens key after Attrs finds it, so an object that is usually absent costs no failed read.
func openIfExists(ctx context.Context, store Store, key string) (io.ReadCloser, error) {
	if _, err := store.Attrs(ctx, key); err != nil {
		return nil, err
	}
	return store.Open(ctx, key)
}

// snapshotKey is a vessel's latest snapshot, overwritten at each upload and never deleted.
func snapshotKey(vessel string) string { return "vessels/" + vessel + ".tar.gz" }

// restoreKey names the snapshot a restored vessel unpacks on its first boot.
func restoreKey(vessel string) string { return "restores/" + vessel + ".json" }

// openGCS authenticates with ADC: the gateway pod's Workload Identity in-cluster.
func openGCS(ctx context.Context, bucket, prefix string) (Store, error) {
	b, err := blobstore.NewGCS(ctx, bucket, 4<<20)
	if err != nil {
		return nil, err
	}
	return blobStore{s: blobstore.Prefix(b, prefix)}, nil
}

// blobStore is the bucket itself, for GCS; an S3 or fs bucket goes through genStore.
type blobStore struct{ s blobstore.Store }

func blobErr(err error) error {
	if errors.Is(err, blobstore.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

func (s blobStore) Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error) {
	a, err := s.s.Put(ctx, key, r, blobstore.PutOptions{Metadata: meta})
	return a.Size, err
}

func (s blobStore) Attrs(ctx context.Context, key string) (Object, error) {
	a, err := s.s.Attrs(ctx, key)
	if err != nil {
		return Object{}, blobErr(err)
	}
	return Object{Size: a.Size, Updated: a.Updated, Metadata: a.Metadata}, nil
}

func (s blobStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := s.s.Open(ctx, key, 0, -1)
	return rc, blobErr(err)
}

type genStore struct{ s *genstore.Store }

func genErr(err error) error {
	if errors.Is(err, genstore.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

func (s genStore) Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error) {
	o, err := s.s.Put(ctx, key, r, genstore.PutOptions{Metadata: meta})
	return o.Size, err
}

func (s genStore) Attrs(ctx context.Context, key string) (Object, error) {
	o, err := s.s.Attrs(ctx, key)
	if err != nil {
		return Object{}, genErr(err)
	}
	return Object{Size: o.Size, Updated: o.Updated, Metadata: o.Metadata}, nil
}

func (s genStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, _, err := s.s.Open(ctx, key, 0, 0, -1)
	return rc, genErr(err)
}
