package blobstore

import (
	"context"
	"io"
	"strings"
)

// NormalizePrefix turns raw into "<dir>/" or "" for bucket root ("/"); empty raw takes defaultPrefix.
func NormalizePrefix(raw, defaultPrefix string) string {
	raw = strings.TrimSpace(raw)
	if raw == "/" {
		return ""
	}
	if raw == "" {
		raw = strings.TrimSpace(defaultPrefix)
	}
	raw = strings.Trim(raw, "/")
	if raw == "" {
		return ""
	}
	return raw + "/"
}

// Prefix scopes every key in s under prefix; an empty prefix returns s unchanged.
func Prefix(s Store, prefix string) Store {
	p := NormalizePrefix(prefix, "")
	if p == "" {
		return s
	}
	return &prefixedStore{s: s, prefix: p}
}

type prefixedStore struct {
	s      Store
	prefix string
}

func (p *prefixedStore) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Attrs, error) {
	a, err := p.s.Put(ctx, p.prefix+key, r, opts)
	a.Key = strings.TrimPrefix(a.Key, p.prefix)
	return a, err
}

func (p *prefixedStore) Open(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	return p.s.Open(ctx, p.prefix+key, offset, length)
}

func (p *prefixedStore) Attrs(ctx context.Context, key string) (Attrs, error) {
	a, err := p.s.Attrs(ctx, p.prefix+key)
	a.Key = strings.TrimPrefix(a.Key, p.prefix)
	return a, err
}

func (p *prefixedStore) Delete(ctx context.Context, key string) error {
	return p.s.Delete(ctx, p.prefix+key)
}

func (p *prefixedStore) List(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	if startAfter != "" {
		startAfter = p.prefix + startAfter
	}
	keys, err := p.s.List(ctx, p.prefix+prefix, startAfter, limit)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = strings.TrimPrefix(k, p.prefix)
	}
	return out, nil
}

func (p *prefixedStore) Close() error {
	return Close(p.s)
}
