package genstore

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
)

func put(t *testing.T, s *Store, key, body string) Object {
	t.Helper()
	obj, err := s.Put(t.Context(), key, strings.NewReader(body), PutOptions{ContentType: "text/plain", Metadata: map[string]string{"k": "v"}})
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return obj
}

func read(t *testing.T, s *Store, key string, gen, offset, length int64) (string, error) {
	rc, _, err := s.Open(t.Context(), key, gen, offset, length)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	return string(b), err
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("client went away") }

// s3TestEnv prefixes the settings that add a real bucket to backends: ENDPOINT, BUCKET, REGION,
// ACCESS_KEY_ID and SECRET_ACCESS_KEY.
const s3TestEnv = "POSEIDON_GENSTORE_TEST_S3_"

// backends is the in-process Memory, plus a real bucket (MinIO, Garage) when the s3TestEnv settings name one.
func backends(t *testing.T) map[string]func(t *testing.T) blobstore.Store {
	out := map[string]func(t *testing.T) blobstore.Store{
		"memory": func(*testing.T) blobstore.Store { return blobstore.NewMemory() },
		"fs": func(t *testing.T) blobstore.Store {
			b, err := blobstore.NewFS(t.TempDir(), "bucket")
			if err != nil {
				t.Fatal(err)
			}
			return b
		},
	}
	env := func(k string) string { return os.Getenv(s3TestEnv + k) }
	if env("ENDPOINT") != "" {
		out["s3"] = func(t *testing.T) blobstore.Store {
			b, err := blobstore.NewS3(blobstore.S3Config{
				Endpoint: env("ENDPOINT"), Region: env("REGION"), Bucket: env("BUCKET"), ForcePathStyle: true,
				AccessKeyID: env("ACCESS_KEY_ID"), SecretAccessKey: env("SECRET_ACCESS_KEY"),
			})
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
	}
	return out
}

// A generation names one write of a key: it reads and deletes only while it is live, and the key
// never hands it out again, not after an overwrite, a delete or a recreate.
func TestGenerations(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, s *Store)
	}{
		{"an overwrite retires the old generation", func(t *testing.T, s *Store) {
			a, b := put(t, s, "o/x", "one"), put(t, s, "o/x", "two")
			if b.Generation <= a.Generation {
				t.Fatalf("generations %d then %d", a.Generation, b.Generation)
			}
			if _, err := read(t, s, "o/x", a.Generation, 0, -1); !errors.Is(err, ErrNotFound) {
				t.Fatalf("old generation read: %v", err)
			}
			if got, err := read(t, s, "o/x", b.Generation, 0, -1); err != nil || got != "two" {
				t.Fatalf("live generation = %q, %v", got, err)
			}
			if err := s.Delete(t.Context(), "o/x", a.Generation); !errors.Is(err, ErrNotFound) {
				t.Fatalf("delete of the old generation = %v", err)
			}
			if err := s.Delete(t.Context(), "o/x", b.Generation); err != nil {
				t.Fatalf("delete of the live generation = %v", err)
			}
			if _, err := s.Attrs(t.Context(), "o/x"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("attrs after delete = %v", err)
			}
		}},
		{"a recreated key moves past its deleted generation", func(t *testing.T, s *Store) {
			a := put(t, s, "o/x", "one")
			if err := s.Delete(t.Context(), "o/x", 0); err != nil {
				t.Fatal(err)
			}
			if err := s.Delete(t.Context(), "o/x", 0); !errors.Is(err, ErrNotFound) {
				t.Fatalf("second delete = %v", err)
			}
			behind := New(s.b, s.prefix)
			behind.now = func() time.Time { return time.Unix(0, 0) }
			b, err := behind.Put(t.Context(), "o/x", strings.NewReader("two"), PutOptions{})
			if err != nil || b.Generation <= a.Generation {
				t.Fatalf("recreated at %d (%v), deleted at %d", b.Generation, err, a.Generation)
			}
			if _, err := read(t, s, "o/x", a.Generation, 0, -1); !errors.Is(err, ErrNotFound) {
				t.Fatalf("deleted generation read: %v", err)
			}
		}},
		{"a failed upload keeps the previous object", func(t *testing.T, s *Store) {
			a := put(t, s, "o/x", "one")
			if _, err := s.Put(t.Context(), "o/x", failingReader{}, PutOptions{}); err == nil {
				t.Fatal("put from a failing reader succeeded")
			}
			got, err := s.Attrs(t.Context(), "o/x")
			if err != nil || got.Generation != a.Generation || got.Metadata["k"] != "v" || got.ContentType != "text/plain" || got.Size != 3 {
				t.Fatalf("attrs = %+v, %v", got, err)
			}
			if body, _ := read(t, s, "o/x", 0, 0, -1); body != "one" {
				t.Fatalf("body = %q", body)
			}
		}},
		{"a range reads its slice of the live object", func(t *testing.T, s *Store) {
			put(t, s, "o/x", "0123456789")
			for _, r := range []struct {
				offset, length int64
				want           string
			}{{2, 3, "234"}, {7, -1, "789"}, {0, -1, "0123456789"}, {4, 0, ""}, {10, -1, ""}} {
				if got, err := read(t, s, "o/x", 0, r.offset, r.length); err != nil || got != r.want {
					t.Errorf("range %d+%d = %q, %v; want %q", r.offset, r.length, got, err, r.want)
				}
			}
		}},
		{"a key and the keys under it are separate objects, listed in key order", func(t *testing.T, s *Store) {
			for _, k := range []string{"o/b", "o/a", "o/a/c", "o/a/1", "p/a"} {
				put(t, s, k, k)
			}
			put(t, s, "o/a", "o/a again")
			if err := s.Delete(t.Context(), "o/b", 0); err != nil {
				t.Fatal(err)
			}
			list := func(prefix string, limit int) []string {
				objs, err := s.List(t.Context(), prefix, limit)
				if err != nil {
					t.Fatal(err)
				}
				var keys []string
				for _, o := range objs {
					keys = append(keys, o.Key)
				}
				return keys
			}
			if got, want := list("o/", 10), []string{"o/a", "o/a/1", "o/a/c"}; !slices.Equal(got, want) {
				t.Fatalf("list o/ = %v, want %v", got, want)
			}
			if got := list("o/a", 2); !slices.Equal(got, []string{"o/a", "o/a/1"}) {
				t.Fatalf("list o/a capped at 2 = %v", got)
			}
			if got, _ := read(t, s, "o/a/1", 0, 0, -1); got != "o/a/1" {
				t.Fatalf("o/a/1 = %q", got)
			}
		}},
	} {
		for name, backend := range backends(t) {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				prefix := "test/" + strings.ReplaceAll(t.Name(), "/", "_") + "/"
				tc.run(t, New(backend(t), prefix))
			})
		}
	}
	m := blobstore.NewMemory()
	s := New(m, "p/")
	put(t, s, "k", "one")
	put(t, s, "k", "two")
	if err := s.Delete(context.Background(), "k", 0); err != nil {
		t.Fatal(err)
	}
	if keys := m.Keys(); !slices.Equal(keys, []string{"p/t/k"}) {
		t.Fatalf("after two puts and a delete the bucket holds %v, want only the tombstone", keys)
	}
}
