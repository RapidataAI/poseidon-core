package dump

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

const linkURL = "https://poseidon.example.com/dump/_share"

var (
	riley    = moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "ves-riley", VesselOwnerID: "Riley@Example.com"}
	pngBytes = func() []byte {
		var b bytes.Buffer
		_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 3)))
		return b.Bytes()
	}()
	// 6000×5000 is 30 MP: a GIF header says so in its first 13 bytes.
	hugeGIF = []byte("GIF89a\x70\x17\x88\x13\x00\x00\x00")
)

var publishPeople = &moduletest.Identity{
	People: map[string]moduleapi.Viewer{"riley": {UserID: "riley@example.com"}, "ana": {UserID: "ana@example.com"}},
	Vessels: map[string]moduleapi.Viewer{
		"riley-vessel": {Vessel: "ves-riley", VesselOwnerID: "riley@example.com"},
		"ana-vessel":   {Vessel: "ves-ana", VesselOwnerID: "ana@example.com"},
	},
}

func publishHost(t *testing.T, store Store) (*moduletest.Host, *Publisher) {
	t.Helper()
	host := dumpHost(t, store, moduletest.WithIdentity(publishPeople),
		moduletest.WithEnv("POSEIDON_DUMP_PUBLIC_LINK_URL", linkURL))
	pub, _ := host.Offered()[dumpapi.ServiceName].(*Publisher)
	if pub == nil {
		t.Fatal("the dump offered no publisher")
	}
	return host, pub
}

func stage(t *testing.T, host *moduletest.Host, path string, body []byte) DumpResponse {
	t.Helper()
	w := host.Do(&riley, http.MethodPost, "/agent/dump?publish=true&path="+url.QueryEscape(path), string(body))
	var resp DumpResponse
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
		t.Fatalf("stage %s = %d %s", path, w.Code, w.Body)
	}
	return resp
}

// publish=true stages a PNG, JPEG or GIF within the image caps, or any other file, under the
// owner's staged prefix, and answers with the publishRef in its one form.
func TestStagingAnImage(t *testing.T) {
	store := newFakeStore()
	host, _ := publishHost(t, store)
	for _, tc := range []struct {
		name, query string
		body        []byte
		want        int
	}{
		{"png", "publish=true&path=board/q3/pnl.png", pngBytes, http.StatusCreated},
		{"pdf", "publish=true&path=notes/a.pdf", []byte("%PDF-1.7 hello"), http.StatusCreated},
		{"broken png", "publish=true&path=a.png", pngBytes[:12], http.StatusBadRequest},
		{"over 25 MP", "publish=true&path=a.gif", hugeGIF, http.StatusBadRequest},
		{"also public", "publish=true&public=true&path=a.png", pngBytes, http.StatusBadRequest},
		{"percent in path", "publish=true&path=a%2525b.png", pngBytes, http.StatusBadRequest},
		{"path too long", "publish=true&path=" + strings.Repeat("a", maxStagedKey), pngBytes, http.StatusBadRequest},
	} {
		w := host.Do(&riley, http.MethodPost, "/agent/dump?"+tc.query, string(tc.body))
		if w.Code != tc.want {
			t.Errorf("%s = %d %s, want %d", tc.name, w.Code, w.Body, tc.want)
		}
	}
	const key = "_staged/riley@example.com/board/q3/pnl.png"
	o, ok := store.objects[key]
	pdf := store.objects["_staged/riley@example.com/notes/a.pdf"]
	if !ok || o.opts.ContentType != "image/png" || o.opts.Public || pdf.opts.ContentType != "application/pdf" ||
		len(store.objects) != 2 {
		t.Fatalf("stored %v, want %s as a private image/png and the pdf", store.objects, key)
	}
	settledNotes(host)
	var resp DumpResponse
	w := host.Do(&riley, http.MethodPost, "/agent/dump?publish=true&path=board/q3/pnl.png", string(pngBytes))
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if want := "https://gw.example.test/dump/" + key + "?publish=1&g=3"; resp.PublishRef != want {
		t.Fatalf("publishRef = %q, want %q", resp.PublishRef, want)
	}
	if notes := settledNotes(host); len(notes) != 2 || !strings.Contains(notes[1].Text, "`board/q3/pnl.png`") {
		t.Fatalf("notes = %v", notes)
	}
}

// Parse takes back exactly what the upload returned, and nothing a hand could bend it into.
func TestPublishRefsParseOnlyAsReturned(t *testing.T) {
	host, pub := publishHost(t, newFakeStore())
	ref := stage(t, host, "a b/c.png", pngBytes).PublishRef
	if st, err := pub.Parse(ref); err != nil || st.Key != "_staged/riley@example.com/a b/c.png" || st.Owner != "riley@example.com" {
		t.Fatalf("Parse(%q) = %+v, %v", ref, st, err)
	}
	for _, bad := range []string{
		strings.Replace(ref, "a%20b", "a b", 1),
		strings.Replace(ref, "https://gw.example.test", "https://evil.example", 1),
		strings.Replace(ref, "https://", "http://", 1),
		strings.Replace(ref, "/dump/", "/dump//", 1),
		strings.Replace(ref, "c.png", "x/../c.png", 1),
		strings.Replace(ref, "c.png", "c%2Epng", 1),
		strings.Replace(ref, "?publish=1&g=", "?g=", 1),
		strings.Replace(ref, "?publish=1&", "?publish=1&publish=1&", 1),
		ref + "&x=1",
		ref + "#frag",
		strings.Replace(ref, "_staged/", "", 1),
		strings.Replace(ref, "&g=1", "&g=0", 1),
		"https://gw.example.test/dump/_staged/RILEY@example.com/c.png?publish=1&g=1",
	} {
		if st, err := pub.Parse(bad); err == nil {
			t.Errorf("Parse(%q) = %+v, want refused", bad, st)
		}
	}
}

// A staged image opens for its owner alone: their session or their own vessel; to anyone else it
// is a missing object, and no listing of another prefix shows it.
func TestStagedImagesServeTheirOwnerAlone(t *testing.T) {
	host, _ := publishHost(t, newFakeStore())
	ref := stage(t, host, "p.png", pngBytes).PublishRef
	for _, tc := range []struct {
		name, cookie, bearer string
		want                 int
	}{
		{"owner signed in", "riley", "", http.StatusOK},
		{"owner's vessel", "", "riley-vessel", http.StatusOK},
		{"anonymous", "", "", http.StatusFound},
		{"another person", "ana", "", http.StatusNotFound},
		{"another owner's vessel", "", "ana-vessel", http.StatusNotFound},
	} {
		r := httptest.NewRequest(http.MethodGet, ref, nil)
		if tc.cookie != "" {
			r.AddCookie(&http.Cookie{Name: "session", Value: tc.cookie})
		}
		if tc.bearer != "" {
			r.Header.Set("Authorization", "Bearer "+tc.bearer)
		}
		w := httptest.NewRecorder()
		host.Handler(nil).ServeHTTP(w, r)
		if w.Code != tc.want || (tc.want == http.StatusOK && !bytes.Equal(w.Body.Bytes(), pngBytes)) {
			t.Errorf("%s = %d, want %d", tc.name, w.Code, tc.want)
		}
	}
	ana := moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "ves-ana", VesselOwnerID: "ana@example.com"}
	if w := host.Do(&ana, http.MethodGet, "/agent/dump?prefix=../", ""); strings.Contains(w.Body.String(), "p.png") {
		t.Fatalf("another owner's listing shows the staged image: %s", w.Body)
	}
}

// The public path serves a live token's image to anyone, with no login, for GET and HEAD only; every
// failure is one indistinguishable 404, and nothing is ever cacheable or indexable.
func TestTheShareLink(t *testing.T) {
	store := newFakeStore()
	host, pub := publishHost(t, store)
	ctx := context.Background()
	st, _ := pub.Parse(stage(t, host, "p.png", pngBytes).PublishRef)
	link := func(st dumpapi.Staged, exp time.Duration) string {
		l, err := pub.Link(st, time.Now().Add(exp))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	live := link(st, time.Minute)
	if len(live) > maxLinkURL || strings.Contains(live, "riley") || strings.Contains(live, "p.png") {
		t.Fatalf("link %q leaks or is too long", live)
	}
	if _, err := pub.Link(st, time.Now().Add(dumpapi.MaxLinkTTL+time.Minute)); err == nil {
		t.Fatal("Link minted past MaxLinkTTL")
	}
	expiring := link(st, time.Second)
	reupload := stage(t, host, "q.png", pngBytes)
	stQ, _ := pub.Parse(reupload.PublishRef)
	stale := link(stQ, time.Minute)
	stage(t, host, "q.png", pngBytes)
	text, _ := pub.Parse(stage(t, host, "t.png", pngBytes).PublishRef)
	store.objects[text.Key] = storedObject{data: []byte("<svg/>"), gen: text.Generation}
	notImage := link(text, time.Minute)
	pub.now = func() time.Time { return time.Now().Add(2 * time.Second) }
	tampered := []byte(live)
	if i := len(tampered) - 2; tampered[i] == 'A' {
		tampered[i] = 'B'
	} else {
		tampered[i] = 'A'
	}

	for _, tc := range []struct {
		name, method, target string
		want                 int
	}{
		{"get", http.MethodGet, live, http.StatusOK},
		{"head", http.MethodHead, live, http.StatusOK},
		{"post", http.MethodPost, live, http.StatusNotFound},
		{"expired", http.MethodGet, expiring, http.StatusNotFound},
		{"re-uploaded since", http.MethodGet, stale, http.StatusNotFound},
		{"not an image", http.MethodGet, notImage, http.StatusNotFound},
		{"tampered", http.MethodGet, string(tampered), http.StatusNotFound},
		{"extra query", http.MethodGet, live + "&x=1", http.StatusNotFound},
		{"too long", http.MethodGet, linkURL + "?t=" + strings.Repeat("A", maxToken+1), http.StatusNotFound},
		{"no token", http.MethodGet, linkURL, http.StatusNotFound},
	} {
		w := host.Do(nil, tc.method, tc.target, "")
		h := w.Header()
		if w.Code != tc.want || h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" ||
			h.Get("X-Robots-Tag") == "" || h.Get("X-Content-Type-Options") != "nosniff" ||
			!strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s = %d %v, want %d", tc.name, w.Code, h, tc.want)
			continue
		}
		switch {
		case tc.want == http.StatusNotFound && w.Body.String() != "not found\n":
			t.Errorf("%s: body %q differs from every other 404", tc.name, w.Body)
		case tc.method == http.MethodGet && tc.want == http.StatusOK &&
			(!bytes.Equal(w.Body.Bytes(), pngBytes) || h.Get("Content-Type") != "image/png"):
			t.Errorf("%s: served %q as %q", tc.name, w.Body, h.Get("Content-Type"))
		}
	}
	if err := pub.Discard(ctx, st); err != nil || store.objects[st.Key].data != nil {
		t.Fatalf("Discard = %v, object left: %v", err, store.objects[st.Key].data != nil)
	}
	if w := host.Do(nil, http.MethodGet, live, ""); w.Code != http.StatusNotFound {
		t.Fatalf("a discarded image still serves: %d", w.Code)
	}
}

// The link URL must be exactly the share path on a host the external ingress routes, not the gateway's.
func TestPublicLinkURLMustBeTheSharePath(t *testing.T) {
	for raw, ok := range map[string]bool{
		linkURL: true,
		"http://poseidon.example.com/dump/_share":       false,
		"https://poseidon.example.com/dump":             false,
		"https://poseidon.example.com/dump/_share/":     false,
		"https://poseidon.example.com/dump/_share?x":    false,
		"https://gw.example.test/dump/_share":           false,
		"https://poseidon.example.com:8443/dump/_share": false,
	} {
		if _, err := parseLinkURL(raw, "https://gw.example.test"); (err == nil) != ok {
			t.Errorf("parseLinkURL(%q) = %v, want ok=%v", raw, err, ok)
		}
	}
}

// A chat channel gets a live share link for the owner's own publishRef only, and the staged image stays.
func TestChatLink(t *testing.T) {
	store := newFakeStore()
	host, pub := publishHost(t, store)
	ctx := context.Background()
	ref := stage(t, host, "anim.gif", []byte("GIF89a\x04\x00\x03\x00\x00\x00\x00;")).PublishRef
	link, ok := host.ImageLink(ctx, "Riley@Example.com", ref)
	if !ok || !strings.HasPrefix(link, linkURL+"?t=") {
		t.Fatalf("ImageLink = %q, %v", link, ok)
	}
	w := httptest.NewRecorder()
	pub.ServeHTTP(w, httptest.NewRequest(http.MethodGet, link, nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/gif" {
		t.Fatalf("serving the chat link = %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	st, _ := pub.Parse(ref)
	if _, ok := store.objects[st.Key]; !ok {
		t.Error("linking for Chat discarded the staged image")
	}
	for name, tc := range map[string]struct{ owner, ref string }{
		"another owner":     {"ana@example.com", ref},
		"an edited ref":     {"riley@example.com", ref + "&x=1"},
		"not a publish ref": {"riley@example.com", "https://example.com/a.gif"},
	} {
		if l, ok := host.ImageLink(ctx, tc.owner, tc.ref); ok {
			t.Errorf("%s: linked %q", name, l)
		}
	}
}
