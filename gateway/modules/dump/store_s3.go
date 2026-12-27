package dump

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/genstore"
)

// GenStore is the Store on an S3-compatible bucket, its generations kept by genstore.
type GenStore struct{ s *genstore.Store }

// NewGenStore wraps a genstore.Store.
func NewGenStore(s *genstore.Store) *GenStore { return &GenStore{s: s} }

func genBlob(o genstore.Object) Blob {
	return Blob{
		Key:          o.Key,
		ContentType:  o.ContentType,
		Size:         o.Size,
		Public:       strings.EqualFold(o.Metadata[publicMetadataKey], "true"),
		CacheControl: o.CacheControl,
		Updated:      o.Updated,
		Generation:   o.Generation,
	}
}

func genErr(err error) error {
	if errors.Is(err, genstore.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// Put implements Store.
func (g *GenStore) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Blob, error) {
	po := genstore.PutOptions{ContentType: opts.ContentType, CacheControl: opts.CacheControl}
	if opts.Public {
		po.Metadata = map[string]string{publicMetadataKey: "true"}
	}
	o, err := g.s.Put(ctx, key, r, po)
	if err != nil {
		return Blob{}, err
	}
	return genBlob(o), nil
}

// Attrs implements Store.
func (g *GenStore) Attrs(ctx context.Context, key string) (Blob, error) {
	o, err := g.s.Attrs(ctx, key)
	if err != nil {
		return Blob{}, genErr(err)
	}
	return genBlob(o), nil
}

// Open implements Store. Public stays unset, as on GCS: gate on Attrs.
func (g *GenStore) Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, Blob, error) {
	return g.open(ctx, key, 0, offset, length)
}

// OpenGeneration implements Store.
func (g *GenStore) OpenGeneration(ctx context.Context, key string, gen int64) (io.ReadCloser, Blob, error) {
	if gen <= 0 {
		return nil, Blob{}, ErrNotFound
	}
	return g.open(ctx, key, gen, 0, -1)
}

func (g *GenStore) open(ctx context.Context, key string, gen, offset, length int64) (io.ReadCloser, Blob, error) {
	rc, o, err := g.s.Open(ctx, key, gen, offset, length)
	if err != nil {
		return nil, Blob{}, genErr(err)
	}
	b := genBlob(o)
	b.Public = false
	return rc, b, nil
}

// List implements Store.
func (g *GenStore) List(ctx context.Context, prefix string, limit int) ([]Blob, error) {
	objs, err := g.s.List(ctx, prefix, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Blob, 0, len(objs))
	for _, o := range objs {
		out = append(out, genBlob(o))
	}
	return out, nil
}

// Delete implements Store.
func (g *GenStore) Delete(ctx context.Context, key string) error {
	return genErr(g.s.Delete(ctx, key, 0))
}

// DeleteGeneration implements Store.
func (g *GenStore) DeleteGeneration(ctx context.Context, key string, gen int64) error {
	if gen <= 0 {
		return ErrNotFound
	}
	return genErr(g.s.Delete(ctx, key, gen))
}
