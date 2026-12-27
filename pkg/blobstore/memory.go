package blobstore

import (
	"bytes"
	"context"
	"io"
	"maps"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// Memory is a Store in process memory, for tests and a local gateway.
type Memory struct {
	mu   sync.Mutex
	objs map[string]memObject
}

type memObject struct {
	attrs Attrs
	data  []byte
}

// NewMemory returns an empty Memory store.
func NewMemory() *Memory { return &Memory{objs: map[string]memObject{}} }

// Open implements Store.
func (m *Memory) Open(_ context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(sliceRange(o.data, offset, length))), nil
}

// Put implements Store; a failed read stores nothing.
func (m *Memory) Put(_ context.Context, key string, r io.Reader, opts PutOptions) (Attrs, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return Attrs{}, err
	}
	a := Attrs{
		Key: key, Size: int64(len(b)), ContentType: opts.ContentType, Metadata: maps.Clone(opts.Metadata),
		Updated: time.Now().UTC(),
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = memObject{attrs: a, data: b}
	return a, nil
}

// Attrs implements Store.
func (m *Memory) Attrs(_ context.Context, key string) (Attrs, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return Attrs{}, ErrNotFound
	}
	return o.attrs, nil
}

// Delete implements Store.
func (m *Memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, key)
	return nil
}

// List implements Store.
func (m *Memory) List(_ context.Context, prefix, startAfter string, limit int) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for k := range m.objs {
		if strings.HasPrefix(k, prefix) && k > startAfter {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys[:min(len(keys), max(limit, 0))], nil
}

// Keys returns every stored key, sorted.
func (m *Memory) Keys() []string {
	keys, _ := m.List(context.Background(), "", "", math.MaxInt)
	return keys
}

// sliceRange is length bytes of b from offset, -1 to the end.
func sliceRange(b []byte, offset, length int64) []byte {
	b = b[min(offset, int64(len(b))):]
	if length >= 0 {
		b = b[:min(length, int64(len(b)))]
	}
	return b
}
