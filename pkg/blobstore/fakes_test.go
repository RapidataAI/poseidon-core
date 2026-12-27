package blobstore

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBucket is the state both fake HTTP APIs serve.
type fakeBucket struct {
	mu   sync.Mutex
	objs map[string]fakeObject
}

type fakeObject struct {
	data    []byte
	ctype   string
	meta    map[string]string
	updated time.Time
}

func newFakeBucket() *fakeBucket { return &fakeBucket{objs: map[string]fakeObject{}} }

func (b *fakeBucket) get(key string) (fakeObject, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	o, ok := b.objs[key]
	return o, ok
}

func (b *fakeBucket) set(key string, o fakeObject) {
	b.mu.Lock()
	defer b.mu.Unlock()
	o.updated = time.Now().UTC().Truncate(time.Second)
	b.objs[key] = o
}

func (b *fakeBucket) del(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.objs[key]
	delete(b.objs, key)
	return ok
}

// keys lists past after (exclusive) up to limit; more reports a truncated listing.
func (b *fakeBucket) keys(prefix, after string, limit int) (keys []string, more bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.objs {
		if strings.HasPrefix(k, prefix) && k > after {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if limit > 0 && len(keys) > limit {
		return keys[:limit], true
	}
	return keys, false
}

// serveRange writes o's bytes, honoring a "bytes=a-b" or "bytes=a-" Range header.
func serveRange(w http.ResponseWriter, r *http.Request, o fakeObject) {
	data, status := o.data, http.StatusOK
	if rg := strings.TrimPrefix(r.Header.Get("Range"), "bytes="); rg != "" {
		from, to, _ := strings.Cut(rg, "-")
		a, _ := strconv.Atoi(from)
		z := len(data) - 1
		if to != "" {
			z, _ = strconv.Atoi(to)
		}
		if a >= len(data) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		z = min(z, len(data)-1)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, z, len(data)))
		data, status = data[a:z+1], http.StatusPartialContent
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// newFakeS3Store is the minio client on path-style requests to an in-process S3 API.
func newFakeS3Store(t *testing.T) Store {
	b := newFakeBucket()
	uploads := struct {
		sync.Mutex
		n int
		m map[string]*fakeUpload
	}{m: map[string]*fakeUpload{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		bucket, rawKey, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		key, err := url.PathUnescape(rawKey)
		if bucket != "bucket" || err != nil {
			http.Error(w, "bad bucket", http.StatusBadRequest)
			return
		}
		noSuchKey := func() {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, "<Error><Code>NoSuchKey</Code><Message>missing</Message></Error>")
			}
		}
		switch {
		case key == "" && r.Method == http.MethodGet:
			q := r.URL.Query()
			after := q.Get("start-after")
			if tok := q.Get("continuation-token"); tok != "" {
				after = tok
			}
			limit, _ := strconv.Atoi(q.Get("max-keys"))
			keys, more := b.keys(q.Get("prefix"), after, limit)
			type content struct{ Key string }
			res := struct {
				XMLName               xml.Name `xml:"ListBucketResult"`
				Name                  string
				Prefix                string
				KeyCount              int
				IsTruncated           bool
				NextContinuationToken string `xml:",omitempty"`
				EncodingType          string `xml:",omitempty"`
				Contents              []content
			}{Name: "bucket", Prefix: q.Get("prefix"), KeyCount: len(keys), IsTruncated: more}
			for _, k := range keys {
				if q.Get("encoding-type") == "url" {
					res.EncodingType = "url"
					res.Contents = append(res.Contents, content{Key: url.QueryEscape(k)})
				} else {
					res.Contents = append(res.Contents, content{Key: k})
				}
			}
			if more {
				res.NextContinuationToken = keys[len(keys)-1]
			}
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(res)
		case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
			uploads.Lock()
			uploads.n++
			id := strconv.Itoa(uploads.n)
			uploads.m[id] = &fakeUpload{head: s3Head(r), parts: map[int][]byte{}}
			uploads.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(struct {
				XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
				Bucket   string
				Key      string
				UploadId string
			}{Bucket: "bucket", Key: key, UploadId: id})
		case r.Method == http.MethodPut && r.URL.Query().Has("uploadId"):
			data, err := readS3Body(r)
			n, _ := strconv.Atoi(r.URL.Query().Get("partNumber"))
			uploads.Lock()
			u := uploads.m[r.URL.Query().Get("uploadId")]
			if err == nil && u != nil {
				u.parts[n] = data
			}
			uploads.Unlock()
			if err != nil || u == nil {
				http.Error(w, "bad part", http.StatusBadRequest)
				return
			}
			w.Header().Set("ETag", fmt.Sprintf(`"part%d"`, n))
		case r.Method == http.MethodPost && r.URL.Query().Has("uploadId"):
			_, _ = io.Copy(io.Discard, r.Body)
			uploads.Lock()
			u := uploads.m[r.URL.Query().Get("uploadId")]
			delete(uploads.m, r.URL.Query().Get("uploadId"))
			uploads.Unlock()
			if u == nil {
				http.Error(w, "no upload", http.StatusNotFound)
				return
			}
			var data []byte
			for i := 1; i <= len(u.parts); i++ {
				data = append(data, u.parts[i]...)
			}
			o := u.head
			o.data = data
			b.set(key, o)
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(struct {
				XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
				Bucket  string
				Key     string
				ETag    string
			}{Bucket: "bucket", Key: key, ETag: `"etag"`})
		case r.Method == http.MethodDelete && r.URL.Query().Has("uploadId"):
			uploads.Lock()
			delete(uploads.m, r.URL.Query().Get("uploadId"))
			uploads.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut:
			data, err := readS3Body(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			o := s3Head(r)
			o.data = data
			b.set(key, o)
			w.Header().Set("ETag", `"etag"`)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			o, ok := b.get(key)
			if !ok {
				noSuchKey()
				return
			}
			h := w.Header()
			h.Set("ETag", `"etag"`)
			h.Set("Last-Modified", o.updated.Format(http.TimeFormat))
			h.Set("Content-Type", o.ctype)
			h.Set("Accept-Ranges", "bytes")
			for k, v := range o.meta {
				h.Set("X-Amz-Meta-"+k, v)
			}
			if r.Method == http.MethodHead {
				h.Set("Content-Length", strconv.Itoa(len(o.data)))
				return
			}
			serveRange(w, r, o)
		case r.Method == http.MethodDelete:
			b.del(key)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unsupported "+r.Method+" "+r.URL.String(), http.StatusNotImplemented)
		}
	}))
	t.Cleanup(srv.Close)
	s, err := NewS3(S3Config{
		Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket", ForcePathStyle: true,
		AccessKeyID: "id", SecretAccessKey: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fakeUpload is a multipart upload in flight: the headers it began with, and its parts so far.
type fakeUpload struct {
	head  fakeObject
	parts map[int][]byte
}

// s3Head is the content headers and user metadata a PUT or an upload's start carries.
func s3Head(r *http.Request) fakeObject {
	meta := map[string]string{}
	for h, v := range r.Header {
		if k, ok := strings.CutPrefix(strings.ToLower(h), "x-amz-meta-"); ok {
			meta[k] = v[0]
		}
	}
	return fakeObject{ctype: r.Header.Get("Content-Type"), meta: meta}
}

// readS3Body reads a PUT body, unwrapping aws-chunked framing when the client streamed it.
func readS3Body(r *http.Request) ([]byte, error) {
	if !strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		return io.ReadAll(r.Body)
	}
	var out bytes.Buffer
	br := bufio.NewReader(r.Body)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		sizeHex, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, err := strconv.ParseInt(sizeHex, 16, 64)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return out.Bytes(), nil
		}
		if _, err := io.CopyN(&out, br, n); err != nil {
			return nil, err
		}
		if _, err := br.Discard(2); err != nil {
			return nil, err
		}
	}
}

// gcsObject is the JSON API's object resource, as much of it as the client reads.
type gcsObject struct {
	Bucket      string            `json:"bucket"`
	Name        string            `json:"name"`
	Size        string            `json:"size,omitempty"`
	ContentType string            `json:"contentType,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Updated     string            `json:"updated,omitempty"`
	Generation  string            `json:"generation,omitempty"`
}

func gcsResource(key string, o fakeObject) gcsObject {
	return gcsObject{
		Bucket: "bucket", Name: key, Size: strconv.Itoa(len(o.data)), ContentType: o.ctype,
		Metadata: o.meta, Updated: o.updated.Format(time.RFC3339Nano), Generation: "1",
	}
}

// newFakeGCSStore is the storage client, pointed by STORAGE_EMULATOR_HOST at an in-process JSON API.
func newFakeGCSStore(t *testing.T) Store {
	b := newFakeBucket()
	notFound := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"code":404,"message":"No such object"}}`)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		writeJSON := func(v any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
		switch {
		case r.Method == http.MethodPost && path == "/upload/storage/v1/b/bucket/o":
			res, ok := readGCSUpload(t, r, b)
			if !ok {
				http.Error(w, "bad upload", http.StatusBadRequest)
				return
			}
			writeJSON(res)
		case path == "/storage/v1/b/bucket/o" && r.Method == http.MethodGet:
			q := r.URL.Query()
			after, before := q.Get("startOffset"), q.Get("endOffset")
			items := []gcsObject{}
			b.mu.Lock()
			for k, o := range b.objs {
				if strings.HasPrefix(k, q.Get("prefix")) && k >= after && (before == "" || k < before) {
					items = append(items, gcsResource(k, o))
				}
			}
			b.mu.Unlock()
			sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
			writeJSON(map[string]any{"kind": "storage#objects", "items": items})
		case strings.HasPrefix(path, "/storage/v1/b/bucket/o/"):
			key, err := url.PathUnescape(strings.TrimPrefix(path, "/storage/v1/b/bucket/o/"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			switch r.Method {
			case http.MethodGet:
				o, ok := b.get(key)
				if !ok {
					notFound(w)
					return
				}
				if r.URL.Query().Get("alt") == "media" {
					serveGCSMedia(w, r, o)
					return
				}
				writeJSON(gcsResource(key, o))
			case http.MethodDelete:
				if !b.del(key) {
					notFound(w)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}
		case (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(path, "/bucket/"):
			key, err := url.PathUnescape(strings.TrimPrefix(path, "/bucket/"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			o, ok := b.get(key)
			if !ok {
				notFound(w)
				return
			}
			serveGCSMedia(w, r, o)
		default:
			t.Logf("gcs fake: %s %s", r.Method, r.URL)
			http.Error(w, "unsupported "+r.Method+" "+path, http.StatusNotImplemented)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", strings.TrimPrefix(srv.URL, "http://"))
	s, err := NewGCS(t.Context(), "bucket", 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func serveGCSMedia(w http.ResponseWriter, r *http.Request, o fakeObject) {
	h := w.Header()
	h.Set("Content-Type", o.ctype)
	h.Set("Last-Modified", o.updated.Format(http.TimeFormat))
	h.Set("X-Goog-Generation", "1")
	h.Set("X-Goog-Metageneration", "1")
	h.Set("X-Goog-Stored-Content-Length", strconv.Itoa(len(o.data)))
	h.Set("X-Goog-Hash", "")
	if r.Method == http.MethodHead {
		h.Set("Content-Length", strconv.Itoa(len(o.data)))
		return
	}
	serveRange(w, r, o)
}

// readGCSUpload stores a multipart upload: the object resource as JSON, then its bytes.
func readGCSUpload(t *testing.T, r *http.Request, b *fakeBucket) (gcsObject, bool) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || r.URL.Query().Get("uploadType") != "multipart" {
		t.Logf("upload %s: %v", r.URL, err)
		return gcsObject{}, false
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	part, err := mr.NextPart()
	if err != nil {
		return gcsObject{}, false
	}
	var res gcsObject
	if err := json.NewDecoder(part).Decode(&res); err != nil {
		return gcsObject{}, false
	}
	part, err = mr.NextPart()
	if err != nil {
		return gcsObject{}, false
	}
	data, err := io.ReadAll(part)
	if err != nil {
		return gcsObject{}, false
	}
	if _, err := mr.NextPart(); err != io.EOF {
		return gcsObject{}, false
	}
	o := fakeObject{data: data, ctype: res.ContentType, meta: res.Metadata}
	b.set(res.Name, o)
	o, _ = b.get(res.Name)
	return gcsResource(res.Name, o), true
}
