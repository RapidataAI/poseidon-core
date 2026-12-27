// Package dump backs the per-user file dump: a persistent bucket prefix each Poseidon user can push files and small
// static pages into, served on a stable URL that keeps working after the
// vessel that wrote it is gone. The bytes live in object storage, not the
// vessel PVC, so a share link survives sleep/delete of any pod.
//
// Trust model: objects are private by default and only reachable through
// the gateway, which SSO-gates them. A per-object PUBLIC opt-in (recorded as
// object metadata, honored by the serving handler) is the only way to bypass
// the cookie check — the bucket itself is never made world-readable, so the
// unscoped exposure preshared key can't turn every dump into a public URL.
package dump

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
)

// publicMetadataKey is the custom object-metadata key that marks a dump object
// as publicly servable (no SSO cookie required). Anything other than the exact
// string "true" is treated as private.
const publicMetadataKey = "poseidon-public"

// ErrNotFound is returned by the store when an object does not exist, so the
// serving handler can map it to a 404 without importing the storage package.
var ErrNotFound = errors.New("dump: object not found")

// Blob is the metadata the upload and serving handlers care about — a
// storage-backend-agnostic view of an object, so the handlers don't depend on
// the GCS types directly (and can be unit-tested against a fake store).
type Blob struct {
	Key          string
	ContentType  string
	Size         int64
	Public       bool
	CacheControl string
	Updated      time.Time
	Generation   int64
}

// PutOptions carries the per-upload knobs: the object's content type, an
// optional Cache-Control, and whether it is a public share (opt-in only).
type PutOptions struct {
	ContentType  string
	CacheControl string
	Public       bool
}

// Store is the object-storage surface the dump handlers depend on. Kept small
// and interface-shaped so tests can substitute an in-memory fake for the GCS
// client (which needs live credentials + a bucket).
type Store interface {
	// Put streams r into the object at key, returning the written blob's
	// metadata. It overwrites any existing object at that key.
	Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Blob, error)
	// Attrs returns the object's metadata (including the public flag) without
	// its bytes. Returns ErrNotFound when the object is absent.
	Attrs(ctx context.Context, key string) (Blob, error)
	// Open returns a reader over length bytes from offset (-1: to the end) plus the object's
	// content metadata, Size being the whole object's. The caller must Close the reader. Returns
	// ErrNotFound when absent. The returned Blob carries content headers only — GCS omits custom
	// metadata on a read, so Public is never set here; gate on Attrs, never on this.
	Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, Blob, error)
	// List returns the objects whose keys start with prefix, in lexical (key)
	// order, capped at limit. Callers pass an owner-scoped prefix — the store
	// does no scoping of its own.
	List(ctx context.Context, prefix string, limit int) ([]Blob, error)
	// Delete removes the object at key. Returns ErrNotFound when absent, so a
	// caller can distinguish "gone now" from "was never there".
	Delete(ctx context.Context, key string) error
	// OpenGeneration is Open while the live object is generation gen; else ErrNotFound.
	OpenGeneration(ctx context.Context, key string, gen int64) (io.ReadCloser, Blob, error)
	// DeleteGeneration is Delete while the live object is generation gen; else ErrNotFound.
	DeleteGeneration(ctx context.Context, key string, gen int64) error
}

// GCSStore is the production Store, backed by a Google Cloud Storage bucket. It
// authenticates via Application Default Credentials — on GKE that resolves to
// the gateway pod's Workload Identity, so there are no static keys to manage.
type GCSStore struct {
	client *storage.Client
	bucket string
	prefix string
}

// NewGCSStore constructs a GCS-backed store for bucket under prefix ("" for root), using ADC.
func NewGCSStore(ctx context.Context, bucket, prefix string) (*GCSStore, func() error, error) {
	client, err := storage.NewClient(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &GCSStore{client: client, bucket: bucket, prefix: prefix}, client.Close, nil
}

func (s *GCSStore) object(key string) *storage.ObjectHandle {
	return s.client.Bucket(s.bucket).Object(s.prefix + key)
}

// Put implements Store.
func (s *GCSStore) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Blob, error) {
	// Closing a writer commits what it has, so a failed read cancels instead.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := s.object(key).NewWriter(ctx)
	w.ContentType = opts.ContentType
	if opts.CacheControl != "" {
		w.CacheControl = opts.CacheControl
	}
	if opts.Public {
		w.Metadata = map[string]string{publicMetadataKey: "true"}
	}
	n, err := io.Copy(w, r)
	if err != nil {
		cancel()
		_ = w.Close()
		return Blob{}, err
	}
	if err := w.Close(); err != nil {
		return Blob{}, err
	}
	attrs := w.Attrs()
	return Blob{
		Key:          key,
		ContentType:  attrs.ContentType,
		Size:         n,
		Public:       opts.Public,
		CacheControl: attrs.CacheControl,
		Updated:      attrs.Updated,
		Generation:   attrs.Generation,
	}, nil
}

// Attrs implements Store.
func (s *GCSStore) Attrs(ctx context.Context, key string) (Blob, error) {
	a, err := s.object(key).Attrs(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotExist) {
			return Blob{}, ErrNotFound
		}
		return Blob{}, err
	}
	return blobFromAttrs(key, a), nil
}

// Open implements Store.
func (s *GCSStore) Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, Blob, error) {
	return s.open(ctx, s.object(key), key, offset, length)
}

// OpenGeneration implements Store.
func (s *GCSStore) OpenGeneration(ctx context.Context, key string, gen int64) (io.ReadCloser, Blob, error) {
	return s.open(ctx, s.object(key).If(storage.Conditions{GenerationMatch: gen}), key, 0, -1)
}

func (s *GCSStore) open(
	ctx context.Context, o *storage.ObjectHandle, key string, offset, length int64,
) (io.ReadCloser, Blob, error) {
	rd, err := o.NewRangeReader(ctx, offset, length)
	if err != nil {
		if missing(err) {
			return nil, Blob{}, ErrNotFound
		}
		return nil, Blob{}, err
	}
	a := rd.Attrs
	return rd, Blob{
		Key:          key,
		ContentType:  a.ContentType,
		Size:         a.Size,
		CacheControl: a.CacheControl,
		Updated:      a.LastModified,
		Generation:   a.Generation,
	}, nil
}

// List implements Store.
func (s *GCSStore) List(ctx context.Context, prefix string, limit int) ([]Blob, error) {
	q := &storage.Query{Prefix: s.prefix + prefix}
	// Ask GCS for only the fields we surface, so a listing over a fat prefix
	// doesn't pull every attribute of every object.
	if err := q.SetAttrSelection([]string{"Name", "Size", "ContentType", "Updated", "Metadata"}); err != nil {
		return nil, err
	}
	it := s.client.Bucket(s.bucket).Objects(ctx, q)
	out := make([]Blob, 0, 64)
	for len(out) < limit {
		a, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		out = append(out, blobFromAttrs(strings.TrimPrefix(a.Name, s.prefix), a))
	}
	return out, nil
}

// Delete implements Store.
func (s *GCSStore) Delete(ctx context.Context, key string) error {
	return deleteObject(ctx, s.object(key))
}

// DeleteGeneration implements Store.
func (s *GCSStore) DeleteGeneration(ctx context.Context, key string, gen int64) error {
	return deleteObject(ctx, s.object(key).If(storage.Conditions{GenerationMatch: gen}))
}

func deleteObject(ctx context.Context, o *storage.ObjectHandle) error {
	if err := o.Delete(ctx); err != nil {
		if missing(err) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// missing is an absent object, or one whose generation precondition failed.
func missing(err error) bool {
	var gerr *googleapi.Error
	return errors.Is(err, storage.ErrObjectNotExist) ||
		(errors.As(err, &gerr) && gerr.Code == http.StatusPreconditionFailed)
}

func blobFromAttrs(key string, a *storage.ObjectAttrs) Blob {
	return Blob{
		Key:          key,
		ContentType:  a.ContentType,
		Size:         a.Size,
		Public:       strings.EqualFold(a.Metadata[publicMetadataKey], "true"),
		CacheControl: a.CacheControl,
		Updated:      a.Updated,
		Generation:   a.Generation,
	}
}
