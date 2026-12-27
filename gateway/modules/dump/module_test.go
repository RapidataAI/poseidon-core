package dump

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

func withStore(store Store, err error) module {
	return module{open: func(context.Context, string, string) (Store, error) { return store, err }, quiet: 50 * time.Millisecond}
}

// settledNotes waits out the upload bursts in flight, then returns the chat notes they posted.
func settledNotes(host *moduletest.Host) []moduletest.ChatNote {
	time.Sleep(200 * time.Millisecond)
	return host.ChatNotes()
}

func registered(h *moduletest.Host) []string {
	var out []string
	for _, r := range h.Routes() {
		out = append(out, string(r.Surface)+" "+r.Pattern)
	}
	slices.Sort(out)
	return out
}

var people = &moduletest.Identity{
	People:  map[string]moduleapi.Viewer{"c1": {UserID: "ana@example.com"}},
	Vessels: map[string]moduleapi.Viewer{"t1": {Vessel: "session-x", VesselOwnerID: "riley@example.com"}},
}

func dumpHost(t *testing.T, store Store, opts ...moduletest.Option) *moduletest.Host {
	t.Helper()
	opts = append([]moduletest.Option{
		moduletest.WithEnv("POSEIDON_DUMP_BUCKET", " example-test-dump "),
		moduletest.WithEnv("POSEIDON_BLOB_BACKEND", "gcs"),
		moduletest.WithEnv("GATEWAY_PUBLIC_URL", "https://gw.example.test/"),
		moduletest.WithIdentity(people),
		moduletest.WithUsers(handleUsers{}),
	}, opts...)
	return moduletest.New(t, withStore(store, nil), opts...)
}

// Without a bucket nothing is served, as in core; with one, the upload route, the /dump/ path
// and, only when its URL is set, the dump host.
func TestRoutesFollowTheBucketAndThePublicURL(t *testing.T) {
	if got := New().Manifest().HostEnv; !slices.Equal(got, []string{"POSEIDON_DUMP_PUBLIC_URL"}) {
		t.Fatalf("HostEnv = %v, want the dump host's URL so a switched-off module still answers it", got)
	}
	if got := registered(moduletest.New(t, withStore(nil, errors.New("opened without a bucket")))); len(got) != 0 {
		t.Fatalf("without a bucket: %v", got)
	}
	want := []string{"agent /agent/dump", "public /dump/"}
	if got := registered(dumpHost(t, newFakeStore())); !slices.Equal(got, want) {
		t.Fatalf("with a bucket: %v", got)
	}
	store := newFakeStore()
	host := dumpHost(t, store, moduletest.WithEnv("POSEIDON_DUMP_PUBLIC_URL", " https://Dump.Example.test/ "))
	_, _ = store.Put(context.Background(), "riley@example.com/a.txt", strings.NewReader("hi"), PutOptions{Public: true})
	if rec := host.Do(nil, "GET", "http://dump.example.test/riley@example.com/a.txt", ""); rec.Code != http.StatusOK || rec.Body.String() != "hi" {
		t.Fatalf("dump host = %d %q", rec.Code, rec.Body)
	}
}

func TestAStoreThatFailsToOpenFailsTheModule(t *testing.T) {
	host := moduletest.NewHost(t, New().Manifest(), moduletest.WithEnv("POSEIDON_DUMP_BUCKET", "b"),
		moduletest.WithEnv("POSEIDON_BLOB_BACKEND", "gcs"))
	if err := withStore(nil, errors.New("no credentials")).Provision(context.Background(), host); err == nil ||
		!strings.Contains(err.Error(), "no credentials") {
		t.Fatalf("provision = %v, want the store's error", err)
	}
}

// A burst of uploads into one chat posts one note, linking the burst's top index.html; a lone
// re-upload stays silent, and a delete posts at once. Uploads answer with path-style gateway URLs.
func TestUploadAndDeleteNotes(t *testing.T) {
	const gw = "https://gw.example.test/dump/riley@example.com/"
	type upload struct{ path, session string }
	cases := []struct {
		name   string
		bursts [][]upload
		want   []moduletest.ChatNote
	}{
		{"one file", [][]upload{{{"reports/a.png", ""}}}, []moduletest.ChatNote{{
			To:     moduleapi.ChatRef{Vessel: "session-x"},
			Text:   "Uploaded `reports/a.png` (2.0 KB) to the file dump.",
			Action: moduleapi.ChatAction{Kind: "dump.upload", URL: gw + "reports/a.png", Label: "Open file"}}}},
		{"a folder", [][]upload{{{"viewer/img/1.png", ""}, {"viewer/index.html", ""}, {"viewer/img/index.html", ""}}}, []moduletest.ChatNote{{
			To:     moduleapi.ChatRef{Vessel: "session-x"},
			Text:   "Uploaded 3 files (6.0 KB) to `viewer/` in the file dump.",
			Action: moduleapi.ChatAction{Kind: "dump.upload", URL: gw + "viewer/index.html", Label: "Open viewer/index.html"}}}},
		{"no shared folder or index", [][]upload{{{"a.txt", ""}, {"b/c.txt", ""}}}, []moduletest.ChatNote{{
			To:     moduleapi.ChatRef{Vessel: "session-x"},
			Text:   "Uploaded 2 files (4.0 KB) to the file dump.",
			Action: moduleapi.ChatAction{Kind: "dump.upload", URL: gw + "a.txt", Label: "Open first file"}}}},
		{"each chat its own burst", [][]upload{{{"a.txt", "s1"}, {"b.txt", "s2"}}}, []moduletest.ChatNote{{
			To:     moduleapi.ChatRef{Vessel: "session-x", SessionKey: "s1"},
			Text:   "Uploaded `a.txt` (2.0 KB) to the file dump.",
			Action: moduleapi.ChatAction{Kind: "dump.upload", URL: gw + "a.txt", Label: "Open file"}}, {
			To:     moduleapi.ChatRef{Vessel: "session-x", SessionKey: "s2"},
			Text:   "Uploaded `b.txt` (2.0 KB) to the file dump.",
			Action: moduleapi.ChatAction{Kind: "dump.upload", URL: gw + "b.txt", Label: "Open file"}}}},
		{"a lone re-upload", [][]upload{{{"page.html", ""}}, {{"page.html", ""}}}, []moduletest.ChatNote{{
			To:     moduleapi.ChatRef{Vessel: "session-x"},
			Text:   "Uploaded `page.html` (2.0 KB) to the file dump.",
			Action: moduleapi.ChatAction{Kind: "dump.upload", URL: gw + "page.html", Label: "Open file"}}}},
	}
	vessel := &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "session-x", VesselOwnerID: "Riley@Example.com"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := dumpHost(t, newFakeStore())
			var got []moduletest.ChatNote
			for _, burst := range tc.bursts {
				for _, u := range burst {
					req := httptest.NewRequest("POST", "/agent/dump?path="+u.path, strings.NewReader(strings.Repeat("x", 2048)))
					req.Header.Set("X-Poseidon-Session", u.session)
					rec := httptest.NewRecorder()
					host.Handler(vessel).ServeHTTP(rec, req)
					if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"url":"`+gw+u.path+`"`) {
						t.Fatalf("upload %s = %d %s", u.path, rec.Code, rec.Body)
					}
				}
				got = settledNotes(host)
			}
			slices.SortFunc(got, func(a, b moduletest.ChatNote) int { return strings.Compare(a.To.SessionKey, b.To.SessionKey) })
			if !slices.Equal(got, tc.want) {
				t.Fatalf("notes =\n%+v\nwant\n%+v", got, tc.want)
			}
			if rec := host.Do(vessel, "DELETE", "/agent/dump?path="+tc.bursts[0][0].path, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("delete = %d %s", rec.Code, rec.Body)
			}
			if notes := host.Notes(); len(notes) != 1 || notes[0].Text != "Deleted `"+tc.bursts[0][0].path+"` from the file dump." ||
				notes[0].Action != (moduleapi.ChatAction{Kind: "dump.delete", Label: tc.bursts[0][0].path}) {
				t.Fatalf("delete notes = %+v", notes)
			}
		})
	}
}

// /dump/ serves a public object to anyone; a private one to a signed-in person or a vessel by
// its agent token, and bounces anyone else to sign-in; without sign-in it serves openly.
func TestThePublicPathKeepsTheReadGate(t *testing.T) {
	store := newFakeStore()
	ctx := context.Background()
	_, _ = store.Put(ctx, "riley@example.com/private.html", strings.NewReader("secret"), PutOptions{ContentType: "text/html"})
	_, _ = store.Put(ctx, "riley@example.com/shared.html", strings.NewReader("shared"), PutOptions{ContentType: "text/html", Public: true})
	get := func(h *moduletest.Host, path string, set func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://gw.example.test"+path, nil)
		if set != nil {
			set(r)
		}
		w := httptest.NewRecorder()
		h.Handler(nil).ServeHTTP(w, r)
		return w
	}
	cookie := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session", Value: "c1"}) }
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer t1") }

	host := dumpHost(t, store)
	if w := get(host, "/dump/riley@example.com/shared.html", nil); w.Code != http.StatusOK || w.Body.String() != "shared" ||
		w.Header().Get("Content-Security-Policy") != sandboxCSP || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("public object = %d %q %v", w.Code, w.Body, w.Header())
	}
	w := get(host, "/dump/riley@example.com/private.html", nil)
	if w.Code != http.StatusFound ||
		w.Header().Get("Location") != "/auth/login?rd=https%3A%2F%2Fgw.example.test%2Fdump%2Friley%40example.com%2Fprivate.html" {
		t.Fatalf("anonymous private object = %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := get(host, "/dump/riley@example.com/missing.html", nil); w.Code != http.StatusFound {
		t.Fatalf("anonymous missing object = %d, want the same bounce as a private one", w.Code)
	}
	for name, set := range map[string]func(*http.Request){"cookie": cookie, "agent token": bearer} {
		if w := get(host, "/dump/riley@example.com/private.html", set); w.Code != http.StatusOK || w.Body.String() != "secret" {
			t.Errorf("%s: private object = %d %q", name, w.Code, w.Body)
		}
	}
	if w := get(host, "/dump/riley@example.com/missing.html", cookie); w.Code != http.StatusNotFound {
		t.Fatalf("signed-in missing object = %d", w.Code)
	}
	open := dumpHost(t, store, moduletest.WithIdentity(&moduletest.Identity{NoSignIn: true}))
	if w := get(open, "/dump/riley@example.com/private.html", nil); w.Code != http.StatusOK {
		t.Fatalf("without sign-in = %d, want served openly", w.Code)
	}
}

// A signed-in person opening a private page is moved under a grant signed with the identity's
// key, and the page's image then loads without the cookie.
func TestAPrivatePageLoadsItsFilesThroughAGrant(t *testing.T) {
	store := newFakeStore()
	ctx := context.Background()
	_, _ = store.Put(ctx, "riley@example.com/deck/index.html", strings.NewReader("<img src=a.png>"), PutOptions{ContentType: "text/html"})
	_, _ = store.Put(ctx, "riley@example.com/deck/a.png", strings.NewReader("png"), PutOptions{ContentType: "image/png"})
	host := dumpHost(t, store)
	get := func(target, dest string, signedIn bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://gw.example.test"+target, nil)
		r.Header.Set("Sec-Fetch-Dest", dest)
		if signedIn {
			r.AddCookie(&http.Cookie{Name: "session", Value: "c1"})
		}
		w := httptest.NewRecorder()
		host.Handler(nil).ServeHTTP(w, r)
		return w
	}
	page := get("/dump/riley@example.com/deck/", "document", true).Header().Get("Location")
	if !strings.HasPrefix(page, "/dump/_grant/") {
		t.Fatalf("navigation went to %q, want a grant", page)
	}
	if w := get(page+"a.png", "image", false); w.Code != http.StatusOK || w.Body.String() != "png" {
		t.Fatalf("image = %d %q", w.Code, w.Body)
	}
	if w := get("/dump/riley@example.com/deck/a.png", "image", false); w.Code != http.StatusFound {
		t.Fatalf("image without the grant = %d, want the login bounce", w.Code)
	}
}

// On S3 an upload serves on its link and a share link opens until the path is uploaded again, as on
// GCS; a backend the module does not know fails it.
func TestAnS3BucketBacksTheDump(t *testing.T) {
	odd := moduletest.NewHost(t, New().Manifest(),
		moduletest.WithEnv("POSEIDON_DUMP_BUCKET", "b"), moduletest.WithEnv("POSEIDON_DUMP_BACKEND", "nfs"))
	if err := New().Provision(context.Background(), odd); err == nil || !strings.Contains(err.Error(), "gcs, s3 or fs") {
		t.Fatalf("provision on backend nfs = %v", err)
	}
	mem := blobstore.NewMemory()
	m := module{blob: func(_ context.Context, cfg blobstore.Config) (blobstore.Store, error) {
		if cfg.Backend != "s3" || cfg.Bucket != "b" || cfg.Prefix != "dump/" || !cfg.S3.ForcePathStyle || cfg.S3.AccessKeyID != "id" {
			t.Errorf("S3 config = %+v", cfg)
		}
		return blobstore.Prefix(mem, cfg.Prefix), nil
	}}
	host := moduletest.New(t, m,
		moduletest.WithEnv("POSEIDON_DUMP_BUCKET", "b"), moduletest.WithEnv("POSEIDON_DUMP_BACKEND", "s3"),
		moduletest.WithEnv("POSEIDON_S3_FORCE_PATH_STYLE", "true"), moduletest.WithEnv("POSEIDON_S3_ACCESS_KEY_ID", "id"),
		moduletest.WithEnv("GATEWAY_PUBLIC_URL", "https://gw.example.test/"),
		moduletest.WithEnv("POSEIDON_DUMP_PUBLIC_LINK_URL", linkURL),
		moduletest.WithIdentity(publishPeople), moduletest.WithUsers(handleUsers{}))
	get := func(target string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: "riley"})
		w := httptest.NewRecorder()
		host.Handler(nil).ServeHTTP(w, r)
		return w
	}
	var up DumpResponse
	if w := host.Do(&riley, http.MethodPost, "/agent/dump?path=notes/a.txt", "hello"); w.Code != http.StatusCreated ||
		json.Unmarshal(w.Body.Bytes(), &up) != nil {
		t.Fatalf("upload = %d %s", w.Code, w.Body)
	}
	if w := get(up.URL); w.Code != http.StatusOK || w.Body.String() != "hello" {
		t.Fatalf("GET %s = %d %q", up.URL, w.Code, w.Body)
	}
	pub, _ := host.Offered()[dumpapi.ServiceName].(*Publisher)
	link := func(ref string) string {
		st, err := pub.Parse(ref)
		if err != nil {
			t.Fatal(err)
		}
		l, err := pub.Link(st, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	first := link(stage(t, host, "p.png", pngBytes).PublishRef)
	second := link(stage(t, host, "p.png", pngBytes).PublishRef)
	if w := host.Do(nil, http.MethodGet, first, ""); w.Code != http.StatusNotFound {
		t.Errorf("share link of the replaced upload = %d, want 404", w.Code)
	}
	if w := host.Do(nil, http.MethodGet, second, ""); w.Code != http.StatusOK {
		t.Errorf("share link of the live upload = %d, want 200", w.Code)
	}
	for _, k := range mem.Keys() {
		if !strings.HasPrefix(k, "dump/") {
			t.Errorf("object %s sits outside the module's prefix, where the transcripts could share the bucket", k)
		}
	}
}
