// Package genstore keeps GCS-style generations over a plain object store (GET, PUT, DELETE, LIST):
// a reference to an overwritten or deleted object stops resolving instead of reaching its successor.
package genstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
)

// ErrNotFound is a key with no live object, or one whose generation is not the one asked for.
var ErrNotFound = errors.New("genstore: object not found")

// Object is a stored object's metadata.
type Object struct {
	Key          string            `json:"-"`
	Size         int64             `json:"size"`
	ContentType  string            `json:"contentType,omitempty"`
	CacheControl string            `json:"cacheControl,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	Updated      time.Time         `json:"updated"`
	Generation   int64             `json:"generation"`
}

// PutOptions is what a Put records beside the bytes.
type PutOptions struct {
	ContentType  string
	CacheControl string
	Metadata     map[string]string
}

// Store keeps m/<key> (metadata, the commit point), d/<key>/<gen> (bytes) and t/<key> (last deleted
// gen). Racing writers of one key: the last metadata write wins; a conditional Delete may drop a Put.
type Store struct {
	b      blobstore.Store
	prefix string
	mu     sync.Mutex
	last   int64
	now    func() time.Time
}

// New keeps the store's objects under prefix in b; two stores may share a bucket on two prefixes.
func New(b blobstore.Store, prefix string) *Store { return &Store{b: b, prefix: prefix, now: time.Now} }

func (s *Store) metaKey(key string) string { return s.prefix + "m/" + key }
func (s *Store) tombKey(key string) string { return s.prefix + "t/" + key }
func (s *Store) dataKey(key string, gen int64) string {
	return s.prefix + "d/" + key + "/" + strconv.FormatInt(gen, 10)
}

func (s *Store) readJSON(ctx context.Context, key string) (Object, error) {
	rc, err := s.b.Open(ctx, key, 0, -1)
	if err != nil {
		return Object{}, backendErr(err)
	}
	defer func() { _ = rc.Close() }()
	var o Object
	if err := json.NewDecoder(rc).Decode(&o); err != nil {
		return Object{}, fmt.Errorf("genstore: %s: %w", key, err)
	}
	return o, nil
}

func (s *Store) writeJSON(ctx context.Context, key string, o Object) error {
	raw, err := json.Marshal(o)
	if err != nil {
		return err
	}
	_, err = s.b.Put(ctx, key, bytes.NewReader(raw), blobstore.PutOptions{})
	return err
}

// nextGeneration is past the key's last generation and any this process handed out, and tracks
// the clock so replicas, which share no counter, still move forward.
func (s *Store) nextGeneration(prev int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := max(s.now().UnixNano(), prev+1, s.last+1)
	s.last = g
	return g
}

// lastGeneration is the key's live or last deleted generation, 0 for a key never written.
func (s *Store) lastGeneration(ctx context.Context, key string) (live Object, prev int64, err error) {
	live, err = s.readJSON(ctx, s.metaKey(key))
	if err == nil {
		return live, live.Generation, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Object{}, 0, err
	}
	tomb, err := s.readJSON(ctx, s.tombKey(key))
	if errors.Is(err, ErrNotFound) {
		return Object{}, 0, nil
	}
	return Object{}, tomb.Generation, err
}

// Put replaces key with r's bytes under a new generation. An error reading r leaves the previous
// object in place.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Object, error) {
	if key == "" {
		return Object{}, errors.New("genstore: empty key")
	}
	live, prev, err := s.lastGeneration(ctx, key)
	if err != nil {
		return Object{}, err
	}
	obj := Object{
		Key: key, ContentType: opts.ContentType, CacheControl: opts.CacheControl, Metadata: opts.Metadata,
		Generation: s.nextGeneration(prev),
	}
	cr := &countingReader{r: r}
	if _, err := s.b.Put(ctx, s.dataKey(key, obj.Generation), cr, blobstore.PutOptions{}); err != nil {
		_ = s.b.Delete(context.WithoutCancel(ctx), s.dataKey(key, obj.Generation))
		return Object{}, err
	}
	obj.Size, obj.Updated = cr.n, time.Now().UTC()
	if err := s.writeJSON(ctx, s.metaKey(key), obj); err != nil {
		_ = s.b.Delete(context.WithoutCancel(ctx), s.dataKey(key, obj.Generation))
		return Object{}, err
	}
	if live.Generation != 0 {
		_ = s.b.Delete(ctx, s.dataKey(key, live.Generation))
	}
	return obj, nil
}

// Attrs returns key's live object, ErrNotFound when absent.
func (s *Store) Attrs(ctx context.Context, key string) (Object, error) {
	o, err := s.readJSON(ctx, s.metaKey(key))
	o.Key = key
	return o, err
}

// Open reads length bytes from offset (-1: to the end) of key's live object, or only while it is
// generation gen when gen is not 0. The caller closes the reader.
func (s *Store) Open(ctx context.Context, key string, gen, offset, length int64) (io.ReadCloser, Object, error) {
	// A Put between reading the metadata and the bytes deletes the old bytes: read it again.
	for range 3 {
		obj, err := s.Attrs(ctx, key)
		if err != nil {
			return nil, Object{}, err
		}
		if gen != 0 && obj.Generation != gen {
			return nil, Object{}, ErrNotFound
		}
		if length == 0 || offset >= obj.Size {
			return io.NopCloser(strings.NewReader("")), obj, nil
		}
		rc, err := s.b.Open(ctx, s.dataKey(key, obj.Generation), offset, length)
		if errors.Is(err, blobstore.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, Object{}, err
		}
		return rc, obj, nil
	}
	return nil, Object{}, ErrNotFound
}

// Delete removes key's live object, or only while it is generation gen when gen is not 0.
// Its tombstone keeps the generation, so the key's next Put never reuses it.
func (s *Store) Delete(ctx context.Context, key string, gen int64) error {
	obj, err := s.Attrs(ctx, key)
	if err != nil {
		return err
	}
	if gen != 0 && obj.Generation != gen {
		return ErrNotFound
	}
	if err := s.writeJSON(ctx, s.tombKey(key), Object{Generation: obj.Generation, Updated: time.Now().UTC()}); err != nil {
		return err
	}
	if err := s.b.Delete(ctx, s.metaKey(key)); err != nil {
		return err
	}
	_ = s.b.Delete(ctx, s.dataKey(key, obj.Generation))
	return nil
}

// List returns the live objects whose keys start with prefix, in key order, at most limit.
func (s *Store) List(ctx context.Context, prefix string, limit int) ([]Object, error) {
	base := s.metaKey("")
	out := make([]Object, 0, min(max(limit, 0), 256))
	after := ""
	for len(out) < limit {
		want := limit - len(out)
		keys, err := s.b.List(ctx, base+prefix, after, want)
		if err != nil {
			return nil, err
		}
		objs := make([]Object, len(keys))
		errs := make([]error, len(keys))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 8)
		for i, k := range keys {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				objs[i], errs[i] = s.Attrs(ctx, strings.TrimPrefix(k, base))
			})
		}
		wg.Wait()
		for i := range keys {
			switch {
			case errors.Is(errs[i], ErrNotFound):
			case errs[i] != nil:
				return nil, errs[i]
			default:
				out = append(out, objs[i])
			}
		}
		if len(keys) < want {
			break
		}
		after = keys[len(keys)-1]
	}
	return out, nil
}

// backendErr reports the backend's absent key as genstore's own.
func backendErr(err error) error {
	if errors.Is(err, blobstore.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
