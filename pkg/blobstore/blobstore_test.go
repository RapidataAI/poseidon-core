package blobstore

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("client went away") }

func put(t *testing.T, s Store, key, body string) Attrs {
	t.Helper()
	a, err := s.Put(t.Context(), key, strings.NewReader(body), PutOptions{})
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return a
}

func read(t *testing.T, s Store, key string, offset, length int64) (string, error) {
	t.Helper()
	rc, err := s.Open(t.Context(), key, offset, length)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	return string(b), err
}

// backends are the in-process Memory, a directory on disk, and the S3 and GCS clients against
// in-process fakes of their HTTP APIs.
func backends(t *testing.T) map[string]func(t *testing.T) Store {
	return map[string]func(t *testing.T) Store{
		"memory": func(*testing.T) Store { return NewMemory() },
		"fs": func(t *testing.T) Store {
			s, err := NewFS(t.TempDir(), "bucket")
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		"s3":  newFakeS3Store,
		"gcs": newFakeGCSStore,
	}
}

func TestStore(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, s Store)
	}{
		{"an object keeps its bytes and its attributes", func(t *testing.T, s Store) {
			opts := PutOptions{
				ContentType: "text/html",
				Metadata:    map[string]string{"poseidon-owner": "ana@example.com"},
			}
			got, err := s.Put(t.Context(), "a/index.html", strings.NewReader("<p>hi</p>"), opts)
			if err != nil || got.Size != 9 || got.Key != "a/index.html" {
				t.Fatalf("put = %+v, %v", got, err)
			}
			a, err := s.Attrs(t.Context(), "a/index.html")
			if err != nil || a.Size != 9 || a.ContentType != opts.ContentType ||
				!maps.Equal(a.Metadata, opts.Metadata) || a.Updated.IsZero() {
				t.Fatalf("attrs = %+v, %v", a, err)
			}
			if body, err := read(t, s, "a/index.html", 0, -1); err != nil || body != "<p>hi</p>" {
				t.Fatalf("body = %q, %v", body, err)
			}
		}},
		{"a range reads its slice", func(t *testing.T, s Store) {
			put(t, s, "r", "0123456789")
			for _, r := range []struct {
				offset, length int64
				want           string
			}{{2, 3, "234"}, {7, -1, "789"}, {0, -1, "0123456789"}, {4, 0, ""}, {8, 10, "89"}} {
				if got, err := read(t, s, "r", r.offset, r.length); err != nil || got != r.want {
					t.Errorf("range %d+%d = %q, %v; want %q", r.offset, r.length, got, err, r.want)
				}
			}
		}},
		{"an absent key is not found, and deleting it succeeds", func(t *testing.T, s Store) {
			put(t, s, "gone", "x")
			if err := s.Delete(t.Context(), "gone"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Attrs(t.Context(), "gone"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("attrs = %v", err)
			}
			if _, err := read(t, s, "gone", 0, -1); !errors.Is(err, ErrNotFound) {
				t.Fatalf("open = %v", err)
			}
			if err := s.Delete(t.Context(), "gone"); err != nil {
				t.Fatalf("second delete = %v", err)
			}
		}},
		{"a failed upload keeps the previous object", func(t *testing.T, s Store) {
			put(t, s, "k", "one")
			if _, err := s.Put(t.Context(), "k", io.MultiReader(strings.NewReader("tw"), failingReader{}), PutOptions{}); err == nil {
				t.Fatal("put from a failing reader succeeded")
			}
			if body, err := read(t, s, "k", 0, -1); err != nil || body != "one" {
				t.Fatalf("body = %q, %v", body, err)
			}
		}},
		{"a key and the keys under it are separate objects, listed in byte order", func(t *testing.T, s Store) {
			for _, k := range []string{"o/b", "o/a/c", "o/a", "o/a/1", "o/ab", "p/a"} {
				put(t, s, k, k)
			}
			list := func(prefix, after string, limit int) []string {
				keys, err := s.List(t.Context(), prefix, after, limit)
				if err != nil {
					t.Fatal(err)
				}
				return keys
			}
			if got, want := list("o/", "", 10), []string{"o/a", "o/a/1", "o/a/c", "o/ab", "o/b"}; !slices.Equal(got, want) {
				t.Fatalf("list o/ = %v, want %v", got, want)
			}
			if got, want := list("o/a", "o/a", 2), []string{"o/a/1", "o/a/c"}; !slices.Equal(got, want) {
				t.Fatalf("list o/a after o/a capped at 2 = %v, want %v", got, want)
			}
			if got := list("q/", "", 10); len(got) != 0 {
				t.Fatalf("list q/ = %v", got)
			}
			if body, _ := read(t, s, "o/a", 0, -1); body != "o/a" {
				t.Fatalf("o/a = %q", body)
			}
		}},
		{"odd keys round-trip and stay inside the bucket", func(t *testing.T, s Store) {
			keys := []string{"w/%41", "w/../../escape", "w/a~", "w/~", "w/x y"}
			for _, k := range keys {
				put(t, s, k, k)
			}
			got, err := s.List(t.Context(), "w/", "", 10)
			if want := slices.Sorted(slices.Values(keys)); err != nil || !slices.Equal(got, want) {
				t.Fatalf("list = %v, %v; want %v", got, err, want)
			}
			for _, k := range keys {
				if body, err := read(t, s, k, 0, -1); err != nil || body != k {
					t.Errorf("%s = %q, %v", k, body, err)
				}
			}
			if f, ok := s.(*FS); ok {
				_ = filepath.WalkDir(filepath.Dir(f.dir), func(p string, _ fs.DirEntry, _ error) error {
					if p != filepath.Dir(f.dir) && !strings.HasPrefix(p, f.dir) {
						t.Errorf("%s sits outside the bucket's directory", p)
					}
					return nil
				})
			}
		}},
	} {
		for name, open := range backends(t) {
			t.Run(name+"/"+tc.name, func(t *testing.T) { tc.run(t, open(t)) })
		}
	}
}

// Reopening a directory removes the temporary files of Puts a crash cut short, never an object
// whose name looks like one, nor a Put another store sharing the directory still has in flight.
func TestNewFSSweepsOnlyAbandonedPuts(t *testing.T) {
	root := t.TempDir()
	s, err := NewFS(root, "bucket")
	if err != nil {
		t.Fatal(err)
	}
	put(t, s, "a/.put-x", "kept")
	dir := filepath.Join(root, "bucket", "a")
	old, fresh := filepath.Join(dir, ".put-1"), filepath.Join(dir, ".put-2")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(old, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if s, err = NewFS(root, "bucket"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("abandoned temp file: %v, want removed", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("in-flight temp file: %v, want kept", err)
	}
	if body, err := read(t, s, "a/.put-x", 0, -1); err != nil || body != "kept" {
		t.Errorf("object a/.put-x = %q, %v", body, err)
	}
}

// Per-store overrides win over POSEIDON_BLOB_BACKEND / POSEIDON_BLOB_BUCKET, and "/" clears the default prefix.
func TestConfigFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name        string
		env         map[string]string
		overrides   StoreOverrides
		wantBackend string
		wantBucket  string
		wantPrefix  string
	}{
		{"defaults", map[string]string{}, StoreOverrides{Bucket: "b", DefaultPrefix: "dump/"}, "", "b", "dump/"},
		{"shared bucket and backend", map[string]string{"POSEIDON_BLOB_BACKEND": " fs ", "POSEIDON_BLOB_BUCKET": " shared "},
			StoreOverrides{DefaultPrefix: "dump/"}, BackendFS, "shared", "dump/"},
		{"per-store overrides win", map[string]string{"POSEIDON_BLOB_BACKEND": "fs", "POSEIDON_BLOB_BUCKET": "shared"},
			StoreOverrides{Backend: "s3", Bucket: "own", Prefix: "custom/sub", DefaultPrefix: "dump/"}, BackendS3, "own", "custom/sub/"},
		{"slash clears prefix to bucket root", map[string]string{"POSEIDON_BLOB_BUCKET": "shared"},
			StoreOverrides{Prefix: "/", DefaultPrefix: "dump/"}, "", "shared", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ConfigFromEnv(func(k string) string { return tc.env[k] }, tc.overrides)
			if cfg.Backend != tc.wantBackend || cfg.Bucket != tc.wantBucket || cfg.Prefix != tc.wantPrefix {
				t.Errorf("got %+v, want backend=%q bucket=%q prefix=%q", cfg, tc.wantBackend, tc.wantBucket, tc.wantPrefix)
			}
		})
	}
	for _, backend := range []string{"nfs", ""} {
		if _, err := Open(context.Background(), Config{Backend: backend, Bucket: "b"}); err == nil {
			t.Errorf("backend %q opened", backend)
		}
	}
}

// Prefix isolates two stores sharing one underlying bucket across Put, Attrs, Open, List and Delete.
func TestPrefixIsolatesStores(t *testing.T) {
	base := NewMemory()
	a := Prefix(base, "dump")
	b := Prefix(base, "transcripts/")
	ctx := context.Background()

	attrs, err := a.Put(ctx, "u/file.txt", strings.NewReader("alpha"), PutOptions{ContentType: "text/plain"})
	if err != nil || attrs.Key != "u/file.txt" {
		t.Fatalf("a.Put = %+v, %v", attrs, err)
	}
	if _, err := b.Put(ctx, "u/file.txt", strings.NewReader("beta"), PutOptions{}); err != nil {
		t.Fatalf("b.Put: %v", err)
	}
	if got, err := read(t, base, "dump/u/file.txt", 0, -1); err != nil || got != "alpha" {
		t.Fatalf("base dump key = %q, %v", got, err)
	}
	if keys, err := a.List(ctx, "u/", "", 10); err != nil || len(keys) != 1 || keys[0] != "u/file.txt" {
		t.Fatalf("a.List = %v, %v", keys, err)
	}
	if err := a.Delete(ctx, "u/file.txt"); err != nil {
		t.Fatalf("a.Delete: %v", err)
	}
	if got, err := read(t, b, "u/file.txt", 0, -1); err != nil || got != "beta" {
		t.Fatalf("b unaffected after a.Delete: %q, %v", got, err)
	}
}

func TestNewS3HTTPWithCAFileDoesNotPanic(t *testing.T) {
	s, err := NewS3(S3Config{
		Bucket:   "b",
		Endpoint: "http://127.0.0.1:9000",
		CAFile:   "/nonexistent/ca.crt",
	})
	if err != nil || s == nil {
		t.Fatalf("NewS3(http + CAFile) = %v, %v; want non-nil store without error", s, err)
	}
}

func TestS3NoSuchBucketIsNotMaskedAsNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, "<Error><Code>NoSuchBucket</Code><Message>bucket missing</Message></Error>")
		}
	}))
	defer srv.Close()

	s, err := NewS3(S3Config{
		Bucket: "missing", Endpoint: srv.URL, Region: "us-east-1", ForcePathStyle: true,
		AccessKeyID: "k", SecretAccessKey: "s",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(t.Context(), "k"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete on NoSuchBucket = %v, want non-ErrNotFound error", err)
	}
}
