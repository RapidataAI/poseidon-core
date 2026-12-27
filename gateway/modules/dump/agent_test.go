package dump

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// withCaller puts the calling vessel into the request context, as the agent surface does.
func withCaller(r *http.Request, ownerID string) *http.Request {
	return withCallerPolicy(r, ownerID, sharedpolicy.Private())
}

func withCallerPolicy(r *http.Request, ownerID string, pol *sharedpolicy.Policy) *http.Request {
	v := moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "t-dump", VesselOwnerID: ownerID, SharedPolicy: pol}
	return r.WithContext(moduleapi.WithViewer(r.Context(), v))
}

func TestDumpUpload_RawBody(t *testing.T) {
	store := newFakeStore()
	h := &DumpHandler{Handle: testHandle, Store: store, PublicBaseURL: "https://dump.example.test", GatewayURL: "https://gw.example.test"}

	r := httptest.NewRequest(http.MethodPost, "/agent/dump?path=reports/out.csv", strings.NewReader("a,b\n1,2\n"))
	r.Header.Set("Content-Type", "text/csv")
	r = withCaller(r, "Riley@Example.com") // mixed case → must lower-case the prefix
	w := httptest.NewRecorder()
	h.HandleUpload(w, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", w.Code, w.Body.String())
	}
	var resp DumpResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	const wantKey = "riley@example.com/reports/out.csv"
	if resp.ObjectPath != wantKey {
		t.Fatalf("objectPath = %q, want %q", resp.ObjectPath, wantKey)
	}
	if resp.URL != "https://dump.example.test/"+wantKey {
		t.Fatalf("url = %q", resp.URL)
	}
	if resp.Public {
		t.Fatalf("object should be private by default")
	}
	obj, ok := store.objects[wantKey]
	if !ok {
		t.Fatalf("object not stored under %q", wantKey)
	}
	if obj.opts.ContentType != "text/csv" {
		t.Fatalf("content type = %q, want text/csv", obj.opts.ContentType)
	}
	if string(obj.data) != "a,b\n1,2\n" {
		t.Fatalf("stored bytes = %q", obj.data)
	}
}

func TestDumpUpload_PublicOptIn(t *testing.T) {
	store := newFakeStore()
	h := &DumpHandler{Handle: testHandle, Store: store, GatewayURL: "https://gw.example.test"}

	r := httptest.NewRequest(http.MethodPost, "/agent/dump?path=index.html&public=true", strings.NewReader("<h1>hi</h1>"))
	r.Header.Set("Content-Type", "text/html")
	r = withCaller(r, "riley@example.com")
	w := httptest.NewRecorder()
	h.HandleUpload(w, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", w.Code, w.Body.String())
	}
	var resp DumpResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if !resp.Public {
		t.Fatalf("public opt-in not honored")
	}
	// No PublicBaseURL → path-style URL on the gateway.
	if resp.URL != "https://gw.example.test/dump/riley@example.com/index.html" {
		t.Fatalf("url = %q", resp.URL)
	}
	if !store.objects["riley@example.com/index.html"].opts.Public {
		t.Fatalf("stored object not marked public")
	}
}

func TestDumpUpload_Multipart(t *testing.T) {
	store := newFakeStore()
	h := &DumpHandler{Handle: testHandle, Store: store}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormFile("file", "notes.txt")
	_, _ = part.Write([]byte("hello dump"))
	_ = mw.Close()

	r := httptest.NewRequest(http.MethodPost, "/agent/dump", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r = withCaller(r, "riley@example.com")
	w := httptest.NewRecorder()
	h.HandleUpload(w, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", w.Code, w.Body.String())
	}
	if string(store.objects["riley@example.com/notes.txt"].data) != "hello dump" {
		t.Fatalf("multipart body not stored")
	}
}

// The caller's identity decides the prefix; without one nothing is written.
func TestDumpUpload_RefusesWithoutAnOwner(t *testing.T) {
	for _, tc := range []struct {
		name, query, owner string
		anonymous          bool
		want               int
	}{
		{"missing path", "", "riley@example.com", false, http.StatusBadRequest},
		{"no owner email", "?path=a.txt", "", false, http.StatusBadRequest},
		{"unauthenticated", "?path=a.txt", "", true, http.StatusUnauthorized},
	} {
		store := newFakeStore()
		r := httptest.NewRequest(http.MethodPost, "/agent/dump"+tc.query, strings.NewReader("x"))
		if !tc.anonymous {
			r = withCaller(r, tc.owner)
		}
		w := httptest.NewRecorder()
		(&DumpHandler{Handle: testHandle, Store: store}).HandleUpload(w, r)
		if w.Code != tc.want || len(store.objects) != 0 {
			t.Errorf("%s: status = %d, stored %d, want %d and nothing stored", tc.name, w.Code, len(store.objects), tc.want)
		}
	}
}

func listHandler(store Store) *DumpHandler {
	return &DumpHandler{Handle: testHandle, Store: store, PublicBaseURL: "https://dump.example.test"}
}

// seedListStore fills a store with two owners, so every listing/delete case
// doubles as a check that the caller only ever sees its own prefix.
func seedListStore(t *testing.T) *fakeStore {
	t.Helper()
	store := newFakeStore()
	for _, key := range []string{
		"riley@example.com/reports/a.csv",
		"riley@example.com/reports/b.csv",
		"riley@example.com/site/index.html",
		"other@example.com/reports/secret.csv",
	} {
		if _, err := store.Put(context.Background(), key, strings.NewReader("x"), PutOptions{}); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	return store
}

// A listing shows the caller's own prefix only, narrowed by ?prefix= (which cannot climb out)
// and cut at ?limit= with truncated set.
func TestDumpList(t *testing.T) {
	for _, tc := range []struct {
		query     string
		code      int
		paths     []string
		truncated bool
	}{
		{"", http.StatusOK, []string{"reports/a.csv", "reports/b.csv", "site/index.html"}, false},
		{"?prefix=reports/", http.StatusOK, []string{"reports/a.csv", "reports/b.csv"}, false},
		{"?prefix=../other@example.com/", http.StatusOK, nil, false},
		{"?limit=2", http.StatusOK, []string{"reports/a.csv", "reports/b.csv"}, true},
		{"?limit=0", http.StatusBadRequest, nil, false},
		{"?limit=-3", http.StatusBadRequest, nil, false},
		{"?limit=abc", http.StatusBadRequest, nil, false},
	} {
		r := withCaller(httptest.NewRequest(http.MethodGet, "/agent/dump"+tc.query, nil), "Riley@Example.com")
		w := httptest.NewRecorder()
		listHandler(seedListStore(t)).ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%q: status = %d, want %d; body=%s", tc.query, w.Code, tc.code, w.Body)
			continue
		}
		if tc.code != http.StatusOK {
			continue
		}
		var resp DumpListResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%q: decode: %v", tc.query, err)
		}
		var got []string
		for _, it := range resp.Items {
			got = append(got, it.Path)
		}
		if !slices.Equal(got, tc.paths) || resp.Truncated != tc.truncated {
			t.Errorf("%q: paths = %v truncated = %v, want %v %v", tc.query, got, resp.Truncated, tc.paths, tc.truncated)
		}
		if len(resp.Items) > 0 && resp.Items[0].URL != "https://dump.example.test/riley@example.com/reports/a.csv" {
			t.Errorf("%q: url = %q, want the full serving URL", tc.query, resp.Items[0].URL)
		}
	}
}

// A delete removes exactly the caller's object; a traversal resolves inside the caller's
// prefix, so another owner's object is never reached.
func TestDumpDelete(t *testing.T) {
	for _, tc := range []struct {
		method, query string
		want          int
		gone          string
	}{
		{http.MethodDelete, "?path=reports/a.csv", http.StatusNoContent, "riley@example.com/reports/a.csv"},
		{http.MethodDelete, "?path=../other@example.com/reports/secret.csv", http.StatusNotFound, ""},
		{http.MethodDelete, "?path=reports/nope.csv", http.StatusNotFound, ""},
		{http.MethodDelete, "", http.StatusBadRequest, ""},
		{http.MethodPatch, "?path=reports/a.csv", http.StatusMethodNotAllowed, ""},
	} {
		store := seedListStore(t)
		before := len(store.objects)
		r := withCaller(httptest.NewRequest(tc.method, "/agent/dump"+tc.query, nil), "riley@example.com")
		w := httptest.NewRecorder()
		listHandler(store).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %q: status = %d, want %d", tc.method, tc.query, w.Code, tc.want)
		}
		wantLeft := before
		if tc.gone != "" {
			wantLeft--
			if _, err := store.Attrs(context.Background(), tc.gone); !errors.Is(err, ErrNotFound) {
				t.Errorf("%q: %s still present (err=%v)", tc.query, tc.gone, err)
			}
		}
		if len(store.objects) != wantLeft {
			t.Errorf("%s %q: %d objects left, want %d", tc.method, tc.query, len(store.objects), wantLeft)
		}
	}
}

// A shared vessel is confined to <owner>/shared/<vessel>/ and only allows public/staged uploads with dump-public.
func TestDumpSharedVesselScoping(t *testing.T) {
	sharedDefault := sharedpolicy.ForTestShared()
	sharedPublicPol := sharedpolicy.ForTestShared(sharedPublic)
	seedShared := func() *fakeStore {
		s := seedListStore(t)
		s.seed("riley@example.com/shared/t-dump/own.txt", "mine", "text/plain", false)
		s.seed("riley@example.com/shared/other-ves/secret.txt", "theirs", "text/plain", false)
		return s
	}
	for _, tc := range []struct {
		name, method, query, body string
		pol                       *sharedpolicy.Policy
		wantCode                  int
		wantKey                   string
		wantPaths                 []string
	}{
		{
			name: "upload lands under shared prefix", method: http.MethodPost,
			query: "?path=reports/a.csv", body: "new", pol: sharedDefault,
			wantCode: http.StatusCreated, wantKey: "riley@example.com/shared/t-dump/reports/a.csv",
		},
		{
			name: "upload traversal stays in shared prefix", method: http.MethodPost,
			query: "?path=../../reports/a.csv", body: "new", pol: sharedDefault,
			wantCode: http.StatusCreated, wantKey: "riley@example.com/shared/t-dump/reports/a.csv",
		},
		{
			name: "public upload refused without dump-public", method: http.MethodPost,
			query: "?path=a.html&public=true", body: "<h1>x</h1>", pol: sharedDefault,
			wantCode: http.StatusForbidden,
		},
		{
			name: "publish upload refused without dump-public", method: http.MethodPost,
			query: "?path=a.txt&publish=true", body: "hi", pol: sharedDefault,
			wantCode: http.StatusForbidden,
		},
		{
			name: "public upload allowed with dump-public under shared prefix", method: http.MethodPost,
			query: "?path=a.html&public=true", body: "<h1>x</h1>", pol: sharedPublicPol,
			wantCode: http.StatusCreated, wantKey: "riley@example.com/shared/t-dump/a.html",
		},
		{
			name: "publish upload allowed with dump-public under vessel-scoped staged prefix", method: http.MethodPost,
			query: "?path=../../notes/a.txt&publish=true", body: "hi", pol: sharedPublicPol,
			wantCode: http.StatusCreated, wantKey: "_staged/riley@example.com/shared/t-dump/notes/a.txt",
		},
		{
			name: "publish upload rejects query-special chars before clean when shared", method: http.MethodPost,
			query: "?path=a%3F/../b.txt&publish=true", body: "hi", pol: sharedPublicPol,
			wantCode: http.StatusBadRequest,
		},
		{
			name: "list sees only own shared prefix", method: http.MethodGet,
			query: "", pol: sharedDefault, wantCode: http.StatusOK, wantPaths: []string{"own.txt"},
		},
		{
			name: "list traversal cannot escape shared prefix", method: http.MethodGet,
			query: "?prefix=../../", pol: sharedDefault, wantCode: http.StatusOK, wantPaths: []string{"own.txt"},
		},
		{
			name: "delete own shared file succeeds", method: http.MethodDelete,
			query: "?path=own.txt", pol: sharedDefault, wantCode: http.StatusNoContent,
		},
		{
			name: "delete owner file outside shared prefix is 404", method: http.MethodDelete,
			query: "?path=../../reports/a.csv", pol: sharedDefault, wantCode: http.StatusNotFound,
		},
		{
			name: "nil policy fails closed to shared", method: http.MethodPost,
			query: "?path=a.html&public=true", body: "<h1>x</h1>", pol: nil,
			wantCode: http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := seedShared()
			pub := &Publisher{Store: store, RefBase: &url.URL{Scheme: "https", Host: "gw.example.test", Path: SharePath}}
			h := &DumpHandler{Handle: testHandle, Store: store, Publisher: pub, PublicBaseURL: "https://dump.example.test"}
			r := withCallerPolicy(httptest.NewRequest(tc.method, "/agent/dump"+tc.query, strings.NewReader(tc.body)), "riley@example.com", tc.pol)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantCode, w.Body.String())
			}
			// Owner's original artifact must never be overwritten or deleted by a shared vessel.
			if string(store.objects["riley@example.com/reports/a.csv"].data) != "x" {
				t.Fatalf("owner artifact was modified: %q", store.objects["riley@example.com/reports/a.csv"].data)
			}
			if tc.wantKey != "" {
				var resp DumpResponse
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if resp.ObjectPath != tc.wantKey {
					t.Fatalf("objectPath = %q, want %q", resp.ObjectPath, tc.wantKey)
				}
			}
			if tc.wantPaths != nil {
				var resp DumpListResponse
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode: %v", err)
				}
				var got []string
				for _, it := range resp.Items {
					got = append(got, it.Path)
				}
				if !slices.Equal(got, tc.wantPaths) {
					t.Fatalf("paths = %v, want %v", got, tc.wantPaths)
				}
			}
		})
	}
}

// Raw and multipart uploads exceeding the handler's byte cap return 413 without storing anything.
func TestDumpUpload_SizeCap(t *testing.T) {
	const limit = 512
	makeMultipart := func(payload string) (*bytes.Buffer, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		part, _ := mw.CreateFormFile("file", "big.txt")
		_, _ = part.Write([]byte(payload))
		_ = mw.Close()
		return &buf, mw.FormDataContentType()
	}
	for _, tc := range []struct {
		name      string
		multipart bool
		size      int
		wantCode  int
	}{
		{"raw within cap", false, 64, http.StatusCreated},
		{"raw over cap", false, limit + 1, http.StatusRequestEntityTooLarge},
		{"multipart within cap", true, 32, http.StatusCreated},
		{"multipart over cap", true, limit + 1, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			h := &DumpHandler{Handle: testHandle, Store: store, maxUploadBytes: limit}
			payload := strings.Repeat("a", tc.size)
			var r *http.Request
			if tc.multipart {
				buf, ct := makeMultipart(payload)
				r = httptest.NewRequest(http.MethodPost, "/agent/dump", buf)
				r.Header.Set("Content-Type", ct)
			} else {
				r = httptest.NewRequest(http.MethodPost, "/agent/dump?path=big.txt", strings.NewReader(payload))
			}
			r = withCaller(r, "riley@example.com")
			w := httptest.NewRecorder()
			h.HandleUpload(w, r)
			if w.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantCode, w.Body.String())
			}
			if tc.wantCode == http.StatusRequestEntityTooLarge && len(store.objects) != 0 {
				t.Fatalf("oversized upload stored %d objects", len(store.objects))
			}
		})
	}
}
