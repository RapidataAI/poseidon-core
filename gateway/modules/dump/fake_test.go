package dump

import (
	"bytes"
	"context"
	"io"
	"sort"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// handleUsers gives each person their id as their handle, as an existing person's handle is the
// email they had; the tests name people by such ids.
type handleUsers struct{ moduleapi.Users }

func (handleUsers) ByID(_ context.Context, ids []string) (map[string]moduleapi.User, error) {
	out := map[string]moduleapi.User{}
	for _, id := range ids {
		if id != "" {
			out[id] = moduleapi.User{ID: id, Handle: id}
		}
	}
	return out, nil
}

var testHandle = handles(handleUsers{})

// fakeStore is the in-memory Store every test of the package uses; each Put is a new generation.
type fakeStore struct {
	objects map[string]storedObject
	gen     int64
}

type storedObject struct {
	data []byte
	opts PutOptions
	gen  int64
}

func newFakeStore() *fakeStore { return &fakeStore{objects: map[string]storedObject{}} }

func (f *fakeStore) seed(key, data, contentType string, public bool) {
	_, _ = f.Put(context.Background(), key, strings.NewReader(data), PutOptions{ContentType: contentType, Public: public})
}

func (f *fakeStore) blob(key string, o storedObject) Blob {
	return Blob{Key: key, ContentType: o.opts.ContentType, Size: int64(len(o.data)), Public: o.opts.Public, Generation: o.gen}
}

func (f *fakeStore) Put(_ context.Context, key string, r io.Reader, opts PutOptions) (Blob, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Blob{}, err
	}
	f.gen++
	f.objects[key] = storedObject{data: data, opts: opts, gen: f.gen}
	return f.blob(key, f.objects[key]), nil
}

func (f *fakeStore) Attrs(_ context.Context, key string) (Blob, error) {
	o, ok := f.objects[key]
	if !ok {
		return Blob{}, ErrNotFound
	}
	return f.blob(key, o), nil
}

func (f *fakeStore) Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, Blob, error) {
	rc, b, err := f.OpenGeneration(ctx, key, 0)
	if err != nil {
		return nil, b, err
	}
	data, _ := io.ReadAll(rc)
	end := int64(len(data))
	if length >= 0 {
		end = min(end, offset+length)
	}
	return io.NopCloser(bytes.NewReader(data[offset:end])), b, nil
}

func (f *fakeStore) OpenGeneration(_ context.Context, key string, gen int64) (io.ReadCloser, Blob, error) {
	o, ok := f.objects[key]
	if !ok || (gen != 0 && o.gen != gen) {
		return nil, Blob{}, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(o.data)), f.blob(key, o), nil
}

func (f *fakeStore) List(_ context.Context, prefix string, limit int) ([]Blob, error) {
	keys := make([]string, 0, len(f.objects))
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]Blob, 0, len(keys))
	for _, k := range keys[:min(len(keys), limit)] {
		out = append(out, f.blob(k, f.objects[k]))
	}
	return out, nil
}

func (f *fakeStore) Delete(ctx context.Context, key string) error {
	return f.DeleteGeneration(ctx, key, 0)
}

func (f *fakeStore) DeleteGeneration(_ context.Context, key string, gen int64) error {
	o, ok := f.objects[key]
	if !ok || (gen != 0 && o.gen != gen) {
		return ErrNotFound
	}
	delete(f.objects, key)
	return nil
}
