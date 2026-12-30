package transcripts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/genstore"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

type fakeStore struct {
	mu   sync.Mutex
	objs map[string][]byte
	meta map[string]map[string]string
}

func newFakeStore() *fakeStore {
	return &fakeStore{objs: map[string][]byte{}, meta: map[string]map[string]string{}}
}

func (s *fakeStore) Put(_ context.Context, key string, r io.Reader, meta map[string]string) (int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objs[key], s.meta[key] = b, meta
	return int64(len(b)), nil
}

func (s *fakeStore) Attrs(_ context.Context, key string) (Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.objs[key]
	if !ok {
		return Object{}, ErrNotFound
	}
	return Object{Size: int64(len(b)), Updated: time.Unix(0, 0), Metadata: s.meta[key]}, nil
}

func (s *fakeStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.objs[key]
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func vesselViewer(name string) *moduleapi.Viewer {
	return &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: name, VesselOwnerID: "ana@example.com", VesselOwnerEmail: "Ana@example.com"}
}

func person(email string) *moduleapi.Viewer {
	return &moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard, UserID: email, Email: email}
}

// forkingHarness forks one chat, keeping the files beside the transcript its pane entry names; a snapshot
// naming no harness ran it.
var forkingHarness = moduleapi.Harness{ID: moduleapi.NativeProvider,
	ChatFiles: func(_, transcript string) func(string) bool {
		dir := strings.TrimPrefix(path.Dir(transcript), "/data/") + "/"
		return func(name string) bool { return strings.HasPrefix(name, dir) }
	}}

func newHost(t *testing.T, store Store, opts ...moduletest.Option) *moduletest.Host {
	t.Helper()
	m := module{open: func(context.Context, string, string) (Store, error) { return store, nil }}
	return moduletest.New(t, m, append([]moduletest.Option{
		moduletest.WithEnv("POSEIDON_TRANSCRIPTS_BACKEND", "gcs"),
		moduletest.WithEnv("POSEIDON_TRANSCRIPTS_BUCKET", " example-test-poseidon-transcripts "),
	}, opts...)...)
}

// Without a bucket nothing is served; on s3 a snapshot lands under the module's prefix, with its metadata.
func TestTheStoreFollowsTheEnvironment(t *testing.T) {
	if got := moduletest.New(t, New()).Routes(); len(got) != 0 {
		t.Fatalf("routes without a bucket: %v", got)
	}
	mem := blobstore.NewMemory()
	m := module{blob: func(_ context.Context, cfg blobstore.Config) (blobstore.Store, error) {
		if cfg.Backend != "s3" || cfg.Bucket != "b" || cfg.Prefix != "transcripts/" || cfg.S3.Endpoint != "http://garage:3900" {
			t.Errorf("S3 config = %+v", cfg)
		}
		return blobstore.Prefix(mem, cfg.Prefix), nil
	}}
	host := moduletest.New(t, m, moduletest.WithEnv("POSEIDON_TRANSCRIPTS_BUCKET", "b"),
		moduletest.WithEnv("POSEIDON_TRANSCRIPTS_BACKEND", "s3"), moduletest.WithEnv("POSEIDON_S3_ENDPOINT", "http://garage:3900"))
	if rec := host.Do(vesselViewer("session-a"), "PUT", "/agent/transcripts?harness=claude", "snap"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
	}
	o, err := genStore{s: genstore.New(mem, "transcripts/")}.Attrs(t.Context(), snapshotKey("session-a"))
	if err != nil || o.Size != 4 || o.Metadata[metaOwner] != "ana@example.com" {
		t.Fatalf("stored %+v, %v (bucket %v)", o, err, mem.Keys())
	}
}

// A vessel overwrites its own snapshot, and nothing over the cap is read.
func TestUploadReplacesTheCallersSnapshot(t *testing.T) {
	store := newFakeStore()
	host := newHost(t, store)
	for _, body := range []string{"first", "second"} {
		if rec := host.Do(vesselViewer("session-a"), "PUT", "/agent/transcripts?harness=claude", body); rec.Code != http.StatusNoContent {
			t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
		}
	}
	if got := string(store.objs[snapshotKey("session-a")]); got != "second" || len(store.objs) != 1 {
		t.Fatalf("stored %q (%d objects)", got, len(store.objs))
	}
	if m := store.meta[snapshotKey("session-a")]; m[metaOwner] != "ana@example.com" || m[metaHarness] != "claude" {
		t.Fatalf("metadata = %v", m)
	}
	req := httptest.NewRequest("PUT", "/agent/transcripts", strings.NewReader(""))
	req.ContentLength = maxSnapshotBytes + 1
	rec := httptest.NewRecorder()
	host.Handler(vesselViewer("session-a")).ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized PUT = %d", rec.Code)
	}
}

// snapshotOf tars files (name → content) the way poseidon-transcripts.sh snapshot does.
func snapshotOf(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func untar(t *testing.T, body []byte) []string {
	t.Helper()
	var names []string
	if err := eachEntry(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil },
		func(h *tar.Header, _ io.Reader) error { names = append(names, h.Name); return nil }); err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

// The author resumes their gone vessel under its own name, or restores the chat into a new vessel when core
// won't; anyone who may read a chat forks it, live or gone, into a vessel that downloads only that chat.
func TestRestoreRoundTrip(t *testing.T) {
	store := newFakeStore()
	spawner := &moduletest.Spawner{}
	cluster := &moduletest.Cluster{Vessels: map[string]moduleapi.VesselInfo{"session-live": {}}}
	authors := &moduletest.Authors{Chats: map[string]moduleapi.ChatInfo{
		"c1": {ID: "c1", Vessel: "session-a", SessionKey: "chat-1", AuthorID: "ana@example.com", Title: "Fix it"},
		"c2": {ID: "c2", Vessel: "session-live", AuthorID: "ana@example.com"},
		"c3": {ID: "c3", Vessel: "session-live", SessionKey: "chat-3", AuthorID: "ana@example.com", Archived: true},
		"c4": {ID: "c4", Vessel: "session-live", SessionKey: "chat-4", AuthorID: "ana@example.com"},
		"c5": {ID: "c5", Vessel: "session-live", AuthorID: "ana@example.com", Archived: true},
	}, Readers: map[string][]string{
		"c3": {"ana@example.com"}, "c4": {"ana@example.com"}, "c5": {"ana@example.com"},
		"c1": {"ana@example.com", "bo@example.com", "viewer@example.com"},
		"c2": {"ana@example.com", "bo@example.com"},
	}}
	authz := moduletest.Authz{Deny: map[string][]moduleapi.Capability{
		"viewer@example.com": {moduleapi.CapSpawnVessel},
	}}
	host := newHost(t, store, moduletest.WithSpawner(spawner), moduletest.WithCluster(cluster),
		moduletest.WithChatAuthors(authors), moduletest.WithHarness(forkingHarness), moduletest.WithAuthz(authz))
	host.Do(vesselViewer("session-a"), "PUT", "/agent/transcripts?harness="+moduleapi.NativeProvider, snapshotOf(t, map[string]string{
		paneEntry("chat-1"): "/data/.claude/projects/-data-sessions-chat-1/a.jsonl\t3\tchat-1\n",
		".claude/projects/-data-sessions-chat-1/a.jsonl":             "mine",
		".claude/projects/-data-sessions-chat-1/a/subagents/x.jsonl": "my subagent",
		paneEntry(""): "/data/.claude/projects/-data-workspace/b.jsonl\t9\t\n",
		".claude/projects/-data-workspace/b.jsonl": "another chat on the vessel",
	}))
	host.Do(vesselViewer("session-live"), "PUT", "/agent/transcripts?harness="+moduleapi.NativeProvider, snapshotOf(t, map[string]string{}))

	ana, bo, cy := person("ana@example.com"), person("bo@example.com"), person("cy@example.com")
	viewer := person("viewer@example.com")
	for _, c := range []struct {
		who  *moduleapi.Viewer
		chat string
		want string
	}{{ana, "c1", `"restorable":true`}, {ana, "c2", `"restorable":false`}, {bo, "c2", `"restorable":true`},
		// Deleting a chat ends only its own session: one beside others leaves the vessel up, the vessel's own takes it down.
		{ana, "c3", `"restorable":true,"pending":false`}, {ana, "c4", `"restorable":false`}, {ana, "c5", `"restorable":false,"pending":true`}} {
		if rec := host.Do(c.who, "GET", "/api/transcripts/chats/"+c.chat, ""); !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s status of %s = %d %s, want %s", c.who.Email, c.chat, rec.Code, rec.Body, c.want)
		}
	}
	for _, c := range []struct {
		who  *moduleapi.Viewer
		chat string
		want int
	}{
		{cy, "c1", http.StatusForbidden},
		{viewer, "c1", http.StatusForbidden},
		{ana, "c2", http.StatusConflict},
		{ana, "nope", http.StatusNotFound},
	} {
		if rec := host.Do(c.who, "POST", "/api/transcripts/chats/"+c.chat+"/restore", ""); rec.Code != c.want {
			t.Errorf("%s restores %s = %d, want %d", c.who.Email, c.chat, rec.Code, c.want)
		}
	}
	if n := len(spawner.Requests()); n != 0 {
		t.Fatalf("refused restores spawned %d vessels", n)
	}

	resumed := host.Do(ana, "POST", "/api/transcripts/chats/c1/restore", "")
	if reqs := spawner.Requests(); resumed.Code != http.StatusCreated || len(reqs) != 1 || reqs[0].Resume != "session-a" ||
		reqs[0].OwnerID != ana.UserID || reqs[0].Chat != nil ||
		strings.TrimSpace(resumed.Body.String()) != `{"vessel":"session-a","chatId":"c1"}` {
		t.Fatalf("author resume = %d %s, spawns %+v", resumed.Code, resumed.Body, reqs)
	}
	if dl := host.Do(vesselViewer("session-a"), "GET", "/agent/transcripts/restore", ""); dl.Header().Get(RestoreScopeHeader) != RestoreScopeVessel {
		t.Fatalf("resumed vessel download = %d %v, want its whole snapshot", dl.Code, dl.Header())
	}
	if notes := host.ChatNotes(); len(notes) != 1 || notes[0].Text != backNote ||
		notes[0].To != (moduleapi.ChatRef{Vessel: "session-a", SessionKey: "chat-1"}) {
		t.Fatalf("notes after an in-place restore = %+v, want its chat told that it is back", notes)
	}

	spawner.ResumeErr = &moduleapi.SpawnError{Status: http.StatusConflict, Code: moduleapi.CodeNotResumable}
	for _, c := range []struct {
		who         *moduleapi.Viewer
		title, note string
	}{{ana, "Fix it", "Restored"}, {bo, "Fork: Fix it", "Forked"}} {
		rec := host.Do(c.who, "POST", "/api/transcripts/chats/c1/restore", "")
		reqs := spawner.Requests()
		last := reqs[len(reqs)-1]
		if rec.Code != http.StatusCreated || last.OwnerID != c.who.UserID ||
			last.Title != c.title || last.Prompt != "" || last.Chat == nil || last.Chat.History == nil ||
			last.Chat.History.FromChatID != "c1" || last.Chat.History.Action.URL != "/chat/c1" ||
			!strings.HasPrefix(last.Chat.History.Note, c.note+" from **Fix it**.") {
			t.Fatalf("%s restore = %d %s, spawns %+v", c.who.Email, rec.Code, rec.Body, reqs)
		}
		var out RestoreResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.ChatID == "" {
			t.Fatalf("restore response %s: %v", rec.Body, err)
		}
		dl := host.Do(vesselViewer(out.Vessel), "GET", "/agent/transcripts/restore", "")
		want := []string{paneEntry("chat-1"), ".claude/projects/-data-sessions-chat-1/a.jsonl",
			".claude/projects/-data-sessions-chat-1/a/subagents/x.jsonl"}
		slices.Sort(want)
		if got := untar(t, dl.Body.Bytes()); dl.Code != http.StatusOK || !slices.Equal(got, want) ||
			dl.Header().Get(RestoreSessionHeader) != "chat-1" {
			t.Fatalf("restore download = %d %v %v, want %v", dl.Code, got, dl.Header(), want)
		}
	}
	if other := host.Do(vesselViewer("session-b"), "GET", "/agent/transcripts/restore", ""); other.Code != http.StatusNoContent {
		t.Fatalf("an unrelated vessel's download = %d", other.Code)
	}
}

// A vessel that boots on an empty disk after archiving itself lost that disk: it gets its own snapshot
// whole, every chat it hosted, and never again the one chat a restore mark started it from.
func TestAVesselThatLostItsDiskGetsEveryChatBack(t *testing.T) {
	store := newFakeStore()
	host := newHost(t, store)
	files := map[string]string{
		".claude/projects/-data-workspace/base.jsonl":     "the vessel's own chat",
		paneEntry("chat-1"):                               "/data/.claude/projects/-data-sessions-chat-1/c1.jsonl\t4\tchat-1\n",
		".claude/projects/-data-sessions-chat-1/c1.jsonl": "a fork, days past its fork point",
		".claude/projects/-data-sessions-cht-2/c2.jsonl":  "another chat",
		"sessions/chat-1/.poseidon-rewind-done":           "a rewind it already took",
	}
	host.Do(vesselViewer("session-a"), "PUT", "/agent/transcripts", snapshotOf(t, files))
	if _, err := store.Put(context.Background(), restoreKey("node-b"),
		strings.NewReader(`{"sourceVessel":"session-a","sessionKey":"chat-1"}`), nil); err != nil {
		t.Fatal(err)
	}
	host.Do(vesselViewer("node-b"), "PUT", "/agent/transcripts", snapshotOf(t, map[string]string{
		".claude/projects/-data-workspace/b.jsonl": "node-b's own turns since its restore",
	}))

	all := slices.Sorted(maps.Keys(files))
	for _, c := range []struct {
		vessel string
		want   []string
	}{{"session-a", all}, {"node-b", []string{".claude/projects/-data-workspace/b.jsonl"}}} {
		dl := host.Do(vesselViewer(c.vessel), "GET", "/agent/transcripts/restore", "")
		if got := untar(t, dl.Body.Bytes()); dl.Code != http.StatusOK || !slices.Equal(got, c.want) ||
			dl.Header().Get(RestoreScopeHeader) != RestoreScopeVessel || dl.Header().Get(RestoreSessionHeader) != "" {
			t.Errorf("%s restore = %d %v %v, want %v whole", c.vessel, dl.Code, got, dl.Header(), c.want)
		}
	}
}

// Every harness salvages: the vessel's owner resumes it on the agent it last ran, and anyone forks a chat
// alone on its vessel whole, on that chat's agent; another harness never forks out of a shared vessel.
func TestEveryHarnessSalvages(t *testing.T) {
	relay := func(name, chat string) *poseidonv1alpha1.Vessel {
		v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
			Spec: poseidonv1alpha1.VesselSpec{Harness: "relay", Model: "relay-6.2-astra", Effort: "high", Chat: chat}}
		v.SetModel(chat, "relay-5.6-luna")
		return v
	}
	cluster := &moduletest.Cluster{K8s: k8stest.NewBuilder().
		WithStatusSubresource(&poseidonv1alpha1.Vessel{}).WithObjects(relay("ves-solo", "solo"), relay("ves-shared", "shared")).Build()}
	readers := []string{"ana@example.com", "bo@example.com"}
	authors := &moduletest.Authors{Chats: map[string]moduleapi.ChatInfo{
		"solo":   {ID: "solo", Vessel: "ves-solo", AuthorID: "ana@example.com", Title: "Solo"},
		"shared": {ID: "shared", Vessel: "ves-shared", AuthorID: "ana@example.com", Title: "Shared"},
		"other":  {ID: "other", Vessel: "ves-shared", SessionKey: "cht_other", AuthorID: "ana@example.com"},
		"bos":    {ID: "bos", Vessel: "ves-shared", SessionKey: "cht_bo", AuthorID: "bo@example.com"},
		"old":    {ID: "old", Vessel: "ves-old", AuthorID: "ana@example.com", Title: "Old"},
	}, Readers: map[string][]string{"solo": readers, "shared": readers, "old": readers, "bos": readers}}
	store, spawner := newFakeStore(), &moduletest.Spawner{}
	host := newHost(t, store, moduletest.WithSpawner(spawner), moduletest.WithCluster(cluster),
		moduletest.WithHarness(moduleapi.Harness{ID: "relay", DefaultProvider: "relay", Providers: []string{"relay"},
			TranscriptStores: []string{".relay/sessions/"}}), moduletest.WithChatAuthors(authors))
	const rollout = ".relay/sessions/2026/11/19/rollout-a.jsonl"
	files := map[string]string{rollout: "the thread", "tmux.conf": "run-shell planted",
		".other/plugins/evil.js": "planted", "workspace/hook.sh": "planted", "../escape": "planted"}
	for _, v := range []string{"ves-solo", "ves-shared"} {
		host.Do(vesselViewer(v), "PUT", "/agent/transcripts?harness=relay", snapshotOf(t, files))
	}
	if _, err := store.Put(t.Context(), snapshotKey("ves-old"), strings.NewReader(snapshotOf(t, files)),
		map[string]string{metaHarness: "relay"}); err != nil {
		t.Fatal(err)
	}

	ana, bo := person("ana@example.com"), person("bo@example.com")
	for _, c := range []struct {
		who        *moduleapi.Viewer
		chat       string
		code       int
		agent      string
		want       moduleapi.SpawnRequest
		downloaded bool
	}{
		{bo, "solo", http.StatusCreated, `{"harness":"relay","model":"relay-5.6-luna","effort":"high"}`,
			moduleapi.SpawnRequest{Harness: "relay", Model: "relay-5.6-luna", Effort: "high"}, true},
		{bo, "old", http.StatusCreated, `{"harness":"relay"}`, moduleapi.SpawnRequest{Harness: "relay"}, true},
		{bo, "bos", http.StatusConflict, `{"harness":"relay","model":"relay-6.2-astra","effort":"high"}`, moduleapi.SpawnRequest{}, false},
		{bo, "shared", http.StatusConflict, `{"harness":"relay","model":"relay-5.6-luna","effort":"high"}`, moduleapi.SpawnRequest{}, false},
		{ana, "shared", http.StatusCreated, `{"harness":"relay","model":"relay-5.6-luna","effort":"high"}`,
			moduleapi.SpawnRequest{Resume: "ves-shared", Harness: "relay", Model: "relay-6.2-astra", Effort: "high"}, false},
	} {
		status := host.Do(c.who, "GET", "/api/transcripts/chats/"+c.chat, "")
		var st StatusResponse
		if err := json.Unmarshal(status.Body.Bytes(), &st); err != nil || st.Restorable != (c.code == http.StatusCreated) {
			t.Errorf("%s status of %s = %s", c.who.Email, c.chat, status.Body)
		}
		if got, _ := json.Marshal(st.Agent); string(got) != c.agent {
			t.Errorf("%s agent of %s = %s, want %s", c.who.Email, c.chat, got, c.agent)
		}
		before := len(spawner.Requests())
		rec := host.Do(c.who, "POST", "/api/transcripts/chats/"+c.chat+"/restore", "")
		if rec.Code != c.code {
			t.Errorf("%s restores %s = %d %s, want %d", c.who.Email, c.chat, rec.Code, rec.Body, c.code)
			continue
		}
		reqs := spawner.Requests()
		if c.code != http.StatusCreated {
			if len(reqs) != before {
				t.Errorf("%s refused restore of %s spawned %+v", c.who.Email, c.chat, reqs[before:])
			}
			continue
		}
		got := reqs[len(reqs)-1]
		if got.Resume != c.want.Resume || got.Harness != c.want.Harness || got.Model != c.want.Model ||
			got.Effort != c.want.Effort || got.Provider != "relay" {
			t.Errorf("%s restores %s with %+v, want the agent of %+v", c.who.Email, c.chat, got, c.want)
		}
		if !c.downloaded {
			continue
		}
		var out RestoreResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		dl := host.Do(vesselViewer(out.Vessel), "GET", "/agent/transcripts/restore", "")
		if names := untar(t, dl.Body.Bytes()); dl.Header().Get(RestoreScopeHeader) != RestoreScopeVessel ||
			!slices.Equal(names, []string{rollout}) {
			t.Errorf("%s fork of %s downloads %v %v, want only its conversation store", c.who.Email, c.chat, names, dl.Header())
		}
	}
	// The resumed vessel's new CR starts without per-chat switches; its first download puts them back.
	fresh := relay("ves-shared", "shared")
	fresh.Status = poseidonv1alpha1.VesselStatus{}
	if err := cluster.K8s.Delete(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
	fresh.ResourceVersion = ""
	if err := cluster.K8s.Create(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
	host.Do(vesselViewer("ves-shared"), "GET", "/agent/transcripts/restore", "")
	if err := cluster.K8s.Get(t.Context(), client.ObjectKeyFromObject(fresh), fresh); err != nil ||
		fresh.ChatModel("shared") != "relay-5.6-luna" {
		t.Errorf("resumed vessel's per-chat models = %v, %v", fresh.Status.Chats, err)
	}
	// A chat opened on the source after the fork was asked for would ride along in its snapshot.
	authors.Chats["late"] = moduleapi.ChatInfo{ID: "late", Vessel: "ves-solo", SessionKey: "cht_late"}
	if dl := host.Do(vesselViewer("node-000000000001"), "GET", "/agent/transcripts/restore", ""); dl.Code != http.StatusNoContent {
		t.Errorf("a fork whose source now hosts another chat downloads %d", dl.Code)
	}
}

// A chat no snapshot restores, or whose snapshot its vessel could not unpack, comes back from its recorded
// messages: the new agent's first prompt holds them, and the chat stream drops that prompt's echo.
func TestAChatWithoutItsConversationSalvagesFromItsMessages(t *testing.T) {
	readers := []string{"ana@example.com", "bo@example.com"}
	long := strings.Repeat("x", maxSalvageTurn)
	var turns []moduleapi.ChatTurn
	turns = append(turns, moduleapi.ChatTurn{Seq: 1, Role: "user", AuthorEmail: "ana@example.com", Text: "draft the contract"})
	for i := int64(2); i < 40; i++ {
		turns = append(turns, moduleapi.ChatTurn{Seq: i, Role: "assistant", Text: long})
	}
	turns = append(turns, moduleapi.ChatTurn{Seq: 40, Role: "assistant", Text: "the start date is still open"})
	authors := &moduletest.Authors{
		Chats: map[string]moduleapi.ChatInfo{
			"lost":  {ID: "lost", Vessel: "ves-lost", AuthorID: "ana@example.com", Title: "Contract"},
			"empty": {ID: "empty", Vessel: "ves-empty", AuthorID: "ana@example.com"},
			"fork":  {ID: "fork", Vessel: "ves-fork", SessionKey: "chat-1", AuthorID: "ana@example.com"},
		},
		IDs: map[moduletest.ChatOf]string{{Vessel: "ves-lost", SessionKey: ""}: "lost", {Vessel: "ves-fork", SessionKey: "chat-1"}: "fork"},
		History: map[moduletest.ChatOf][]moduleapi.ChatTurn{{Vessel: "ves-lost", SessionKey: ""}: turns,
			{Vessel: "ves-fork", SessionKey: "chat-1"}: turns[:1]},
		Readers: map[string][]string{"lost": readers, "empty": readers, "fork": readers},
	}
	store, spawner := newFakeStore(), &moduletest.Spawner{}
	host := newHost(t, store, moduletest.WithSpawner(spawner), moduletest.WithCluster(&moduletest.Cluster{}),
		moduletest.WithChatAuthors(authors), moduletest.WithHarness(forkingHarness))
	host.Do(vesselViewer("ves-fork"), "PUT", "/agent/transcripts?harness="+moduleapi.NativeProvider, snapshotOf(t, map[string]string{
		".claude/projects/-data-sessions-chat-1/a.jsonl": "the fork's conversation",
	}))
	ana := person("ana@example.com")

	if rec := host.Do(ana, "GET", "/api/transcripts/chats/lost", ""); !strings.Contains(rec.Body.String(),
		`"snapshot":null,"restorable":true,"pending":false,"fromMessages":true`) {
		t.Fatalf("status of a chat without a snapshot = %s", rec.Body)
	}
	if rec := host.Do(ana, "POST", "/api/transcripts/chats/empty/restore", ""); rec.Code != http.StatusConflict {
		t.Fatalf("restoring a chat with no message = %d", rec.Code)
	}
	rec := host.Do(ana, "POST", "/api/transcripts/chats/lost/restore", "")
	reqs := spawner.Requests()
	if rec.Code != http.StatusCreated || len(reqs) != 1 || reqs[0].Resume != "" || reqs[0].Chat.History.FromChatID != "lost" ||
		!strings.Contains(reqs[0].Chat.History.Note, "Its agent's own record was lost. The agent read the messages above") {
		t.Fatalf("salvage = %d %s, spawns %+v", rec.Code, rec.Body, reqs)
	}
	var out RestoreResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	dl := host.Do(vesselViewer(out.Vessel), "GET", "/agent/transcripts/restore", "")
	prompt := dl.Body.String()
	if dl.Header().Get(RestoreScopeHeader) != RestoreScopeMessages || len(prompt) > maxSalvageBytes ||
		!strings.Contains(prompt, "draft the contract") || !strings.Contains(prompt, "the start date is still open") ||
		!strings.Contains(prompt, "messages left out to fit") || !host.RelayEcho(prompt) {
		t.Fatalf("salvage download = %d %v, %d bytes", dl.Code, dl.Header(), len(prompt))
	}

	// A fork from a snapshot its vessel could not unpack asks again for the chat's messages.
	bo := person("bo@example.com")
	rec = host.Do(bo, "POST", "/api/transcripts/chats/fork/restore", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	for query, scope := range map[string]string{"": "", "?from=messages": RestoreScopeMessages} {
		dl := host.Do(vesselViewer(out.Vessel), "GET", "/agent/transcripts/restore"+query, "")
		if dl.Header().Get(RestoreScopeHeader) != scope {
			t.Errorf("fork download%s = %d %v, want scope %q", query, dl.Code, dl.Header(), scope)
		}
	}
	if notes := host.ChatNotes(); len(notes) != 1 || notes[0].Text != backFromMessagesNote || notes[0].To.Vessel != out.Vessel {
		t.Errorf("notes = %+v, want the fork's chat told that its agent only read the messages", notes)
	}

	// A vessel resumed in place on a snapshot that does not unpack: no chat is told it is back until each
	// has its messages, its own chat's as the boot prompt and another's queued into that chat's session.
	const own = "ves-own"
	for key, c := range map[string]moduleapi.ChatInfo{"": {ID: "own"}, "chat-2": {ID: "beside"},
		"chat-3": {ID: "deleted", Archived: true}} {
		c.Vessel, c.SessionKey, c.AuthorID = own, key, "ana@example.com"
		authors.Chats[c.ID] = c
		authors.IDs[moduletest.ChatOf{Vessel: own, SessionKey: key}] = c.ID
		authors.History[moduletest.ChatOf{Vessel: own, SessionKey: key}] = []moduleapi.ChatTurn{{Seq: 1, Role: "user", Text: "asked in " + c.ID}}
	}
	whole := snapshotOf(t, map[string]string{".claude/projects/-data-workspace/a.jsonl": long})
	host.Do(vesselViewer(own), "PUT", "/agent/transcripts?harness="+moduleapi.NativeProvider, whole[:len(whole)/2])
	before := len(host.ChatNotes())
	host.Do(vesselViewer(own), "GET", "/agent/transcripts/restore", "")
	if notes := host.ChatNotes()[before:]; len(notes) != 0 {
		t.Errorf("a broken snapshot was announced as restored: %+v", notes)
	}
	dl = host.Do(vesselViewer(own), "GET", "/agent/transcripts/restore?from=messages", "")
	if dl.Header().Get(RestoreScopeHeader) != RestoreScopeMessages || !strings.Contains(dl.Body.String(), "asked in own") {
		t.Errorf("own messages = %d %v %s", dl.Code, dl.Header(), dl.Body)
	}
	if in := host.Injected(); len(in) != 1 || in[0].To != (moduleapi.ChatRef{Vessel: own, SessionKey: "chat-2"}) ||
		!strings.Contains(in[0].Prompt, "asked in beside") {
		t.Errorf("injected = %+v, want the open chat beside it alone", in)
	}
	var told []string
	for _, n := range host.ChatNotes()[before:] {
		if n.Text == backFromMessagesNote {
			told = append(told, n.To.SessionKey)
		}
	}
	slices.Sort(told)
	if !slices.Equal(told, []string{"", "chat-2"}) {
		t.Errorf("chats told they came back from their messages = %q", told)
	}
}
