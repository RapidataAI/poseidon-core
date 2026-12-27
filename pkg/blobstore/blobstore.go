// Package blobstore is the object store a gateway feature keeps its bytes in: a Google Cloud Storage
// bucket, an S3-compatible bucket (AWS, R2, MinIO, Garage) or a directory on local disk.
package blobstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ErrNotFound is a key that holds no object.
var ErrNotFound = errors.New("blobstore: object not found")

// Attrs is a stored object's metadata.
type Attrs struct {
	Key         string
	Size        int64
	ContentType string
	Metadata    map[string]string
	Updated     time.Time
}

// PutOptions is what a Put records beside the bytes.
type PutOptions struct {
	ContentType string
	Metadata    map[string]string
}

// Store is one bucket. It needs neither versioning nor conditional writes.
type Store interface {
	// Put replaces key with r's bytes. An error reading r leaves the previous object in place.
	Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Attrs, error)
	// Open reads length bytes from offset (-1: to the end); ErrNotFound when absent. The caller closes it.
	Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error)
	// Attrs returns key's metadata; ErrNotFound when absent.
	Attrs(ctx context.Context, key string) (Attrs, error)
	// Delete succeeds on an absent key.
	Delete(ctx context.Context, key string) error
	// List returns up to limit keys starting with prefix and after startAfter, in byte order.
	List(ctx context.Context, prefix, startAfter string, limit int) ([]string, error)
}

// The backends Open knows.
const (
	BackendGCS = "gcs"
	BackendS3  = "s3"
	BackendFS  = "fs"
)

// Config picks a backend, the bucket on it, and an optional key prefix.
type Config struct {
	Backend string
	Bucket  string
	// Prefix namespaces every key under one directory (e.g. "dump/"); empty writes at the bucket root.
	Prefix string
	// S3 is the connection for BackendS3; its Bucket is set from Bucket.
	S3 S3Config
	// FSRoot is the directory BackendFS keeps one subdirectory per bucket in.
	FSRoot string
}

// StoreOverrides carries one feature's optional overrides over POSEIDON_BLOB_BACKEND and POSEIDON_BLOB_BUCKET.
type StoreOverrides struct {
	Backend       string
	Bucket        string
	Prefix        string
	DefaultPrefix string
}

// ConfigFromEnv reads a store's config: per-store overrides win over POSEIDON_BLOB_BACKEND and
// POSEIDON_BLOB_BUCKET; POSEIDON_S3_* and POSEIDON_BLOB_FS_ROOT reach the s3 and fs backends.
func ConfigFromEnv(getenv func(string) string, o StoreOverrides) Config {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	bucket := cmp.Or(strings.TrimSpace(o.Bucket), get("POSEIDON_BLOB_BUCKET"))
	backend := cmp.Or(strings.TrimSpace(o.Backend), get("POSEIDON_BLOB_BACKEND"))
	return Config{
		Backend: backend,
		Bucket:  bucket,
		Prefix:  NormalizePrefix(o.Prefix, o.DefaultPrefix),
		S3:      S3ConfigFromEnv(getenv, bucket),
		FSRoot:  get("POSEIDON_BLOB_FS_ROOT"),
	}
}

// Open builds the store cfg names. It reaches the bucket only on the first request.
func Open(ctx context.Context, cfg Config) (Store, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("blobstore: no bucket")
	}
	var (
		s   Store
		err error
	)
	switch cfg.Backend {
	case BackendGCS:
		s, err = NewGCS(ctx, cfg.Bucket, 0)
	case BackendS3:
		s3 := cfg.S3
		s3.Bucket = cfg.Bucket
		s, err = NewS3(s3)
	case BackendFS:
		s, err = NewFS(cfg.FSRoot, cfg.Bucket)
	case "":
		return nil, errors.New("blobstore: no backend (POSEIDON_BLOB_BACKEND: gcs, s3 or fs)")
	default:
		return nil, fmt.Errorf("blobstore: backend must be gcs, s3 or fs, got %q", cfg.Backend)
	}
	if err != nil {
		return nil, err
	}
	return Prefix(s, cfg.Prefix), nil
}

// Close releases what s holds open, if anything.
func Close(s Store) error {
	if c, ok := s.(io.Closer); ok {
		return c.Close()
	}
	return nil
}
