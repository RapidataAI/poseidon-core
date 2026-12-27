package blobstore

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// FS is a Store in one directory on local disk, for a single gateway replica (k3s, a laptop).
// An object is one file: its bytes, a JSON trailer of its attrs, then the trailer's length as 8
// big-endian bytes, so a rename commits bytes and attrs at once.
type FS struct{ dir string }

// fsSuffix ends every object file. Escaped key segments never hold it, so the object at "a" and the
// objects under "a/" (a file "a~" and a directory "a") never collide.
const fsSuffix = "~"

// fsTemp starts the name of a Put in flight; it holds no fsSuffix, so List never reads one.
const fsTemp = ".put-"

// maxTrailer bounds the attrs an Open reads.
const maxTrailer = 1 << 20

// NewFS keeps bucket's objects under root/bucket, creating the directory and removing the
// hour-old temporary files of Puts a crash cut short.
func NewFS(root, bucket string) (*FS, error) {
	if root == "" {
		return nil, errors.New("blobstore: fs needs a root directory (POSEIDON_BLOB_FS_ROOT)")
	}
	if bucket == "" || bucket == "." || bucket == ".." || strings.ContainsAny(bucket, `/\`) {
		return nil, fmt.Errorf("blobstore: fs bucket %q is not one directory name", bucket)
	}
	dir := filepath.Join(root, bucket)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), fsTemp) && !strings.HasSuffix(d.Name(), fsSuffix) {
			// Another store on the same directory may be writing one right now.
			if info, ierr := d.Info(); ierr == nil && time.Since(info.ModTime()) > time.Hour {
				_ = os.Remove(p)
			}
		}
		return nil
	})
	return &FS{dir: dir}, nil
}

// escapeSegment keeps a key segment a plain file name: no "~", no "/", never "." or "..".
func escapeSegment(seg string) string {
	switch seg {
	case "":
		return "%"
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	var b strings.Builder
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; c {
		case '%', '~', '\\', 0:
			fmt.Fprintf(&b, "%%%02X", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func unescapeSegment(name string) (string, error) {
	if name == "%" {
		return "", nil
	}
	return url.PathUnescape(name)
}

func (f *FS) path(key string) (string, error) {
	if key == "" {
		return "", errors.New("blobstore: empty key")
	}
	segs := strings.Split(key, "/")
	for i, s := range segs {
		segs[i] = escapeSegment(s)
	}
	segs[len(segs)-1] += fsSuffix
	return filepath.Join(append([]string{f.dir}, segs...)...), nil
}

type fsTrailer struct {
	ContentType string            `json:"contentType,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Updated     time.Time         `json:"updated"`
}

// Put implements Store.
func (f *FS) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) (Attrs, error) {
	p, err := f.path(key)
	if err != nil {
		return Attrs{}, err
	}
	// A Delete may remove an emptied parent between the MkdirAll and the CreateTemp: try again.
	var out *os.File
	for range 3 {
		if err = os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return Attrs{}, err
		}
		if out, err = os.CreateTemp(filepath.Dir(p), fsTemp+"*"); !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	if err != nil {
		return Attrs{}, err
	}
	t := fsTrailer{ContentType: opts.ContentType, Metadata: opts.Metadata, Updated: time.Now().UTC()}
	n, err := writeObject(out, ctxReader{ctx, r}, t)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(out.Name(), p)
	}
	if err != nil {
		_ = os.Remove(out.Name())
		return Attrs{}, err
	}
	syncDir(filepath.Dir(p))
	return t.attrs(key, n), nil
}

// syncDir makes a rename into dir survive a power loss; it is best-effort.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// writeObject writes r's bytes and t's trailer to out and syncs it, returning the byte count.
func writeObject(out *os.File, r io.Reader, t fsTrailer) (int64, error) {
	n, err := io.Copy(out, r)
	if err != nil {
		return n, err
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return n, err
	}
	raw = binary.BigEndian.AppendUint64(raw, uint64(len(raw)))
	if _, err := out.Write(raw); err != nil {
		return n, err
	}
	return n, out.Sync()
}

func (t fsTrailer) attrs(key string, size int64) Attrs {
	return Attrs{
		Key: key, Size: size, ContentType: t.ContentType, Metadata: t.Metadata, Updated: t.Updated,
	}
}

// open returns the object's file, its trailer and the length of its bytes.
func (f *FS) open(key string) (*os.File, fsTrailer, int64, error) {
	p, err := f.path(key)
	if err != nil {
		return nil, fsTrailer{}, 0, err
	}
	file, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fsTrailer{}, 0, ErrNotFound
	}
	if err != nil {
		return nil, fsTrailer{}, 0, err
	}
	t, size, err := readTrailer(file)
	if err != nil {
		_ = file.Close()
		return nil, fsTrailer{}, 0, fmt.Errorf("blobstore: %s: %w", p, err)
	}
	return file, t, size, nil
}

func readTrailer(file *os.File) (fsTrailer, int64, error) {
	st, err := file.Stat()
	if err != nil {
		return fsTrailer{}, 0, err
	}
	if st.Size() < 8 {
		return fsTrailer{}, 0, errors.New("corrupt trailer")
	}
	var tail [8]byte
	if _, err := file.ReadAt(tail[:], st.Size()-8); err != nil {
		return fsTrailer{}, 0, err
	}
	u := binary.BigEndian.Uint64(tail[:])
	if u > maxTrailer || int64(u) > st.Size()-8 {
		return fsTrailer{}, 0, errors.New("corrupt trailer")
	}
	tlen := int64(u)
	size := st.Size() - 8 - tlen
	raw := make([]byte, tlen)
	if _, err := file.ReadAt(raw, size); err != nil {
		return fsTrailer{}, 0, err
	}
	var t fsTrailer
	return t, size, json.Unmarshal(raw, &t)
}

// Open implements Store.
func (f *FS) Open(_ context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	file, _, size, err := f.open(key)
	if err != nil {
		return nil, err
	}
	offset = min(max(offset, 0), size)
	n := size - offset
	if length >= 0 {
		n = min(n, length)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(file, offset, n), file}, nil
}

// Attrs implements Store.
func (f *FS) Attrs(_ context.Context, key string) (Attrs, error) {
	file, t, size, err := f.open(key)
	if err != nil {
		return Attrs{}, err
	}
	_ = file.Close()
	return t.attrs(key, size), nil
}

// Delete implements Store, and removes the directories it empties.
func (f *FS) Delete(_ context.Context, key string) error {
	p, err := f.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for d := filepath.Dir(p); d != f.dir && strings.HasPrefix(d, f.dir); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			break
		}
	}
	return nil
}

// List implements Store. It walks the deepest directory the prefix names in full.
func (f *FS) List(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	base, dirKey := f.dir, ""
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		dirKey = prefix[:i+1]
		for s := range strings.SplitSeq(prefix[:i], "/") {
			base = filepath.Join(base, escapeSegment(s))
		}
	}
	var keys []string
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() || !strings.HasSuffix(name, fsSuffix) || strings.Count(name, fsSuffix) != 1 {
			return nil
		}
		rel, err := filepath.Rel(base, strings.TrimSuffix(p, fsSuffix))
		if err != nil {
			return err
		}
		segs := strings.Split(filepath.ToSlash(rel), "/")
		for i, s := range segs {
			if segs[i], err = unescapeSegment(s); err != nil {
				return nil
			}
		}
		if k := dirKey + strings.Join(segs, "/"); strings.HasPrefix(k, prefix) && k > startAfter {
			keys = append(keys, k)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	return keys[:min(len(keys), max(limit, 0))], nil
}

// ctxReader stops a copy once its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
