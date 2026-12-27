package inbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// legacyBuckets is the Inbox's wire shape before buckets could be registered: the oracle
// every encoding below must match byte for byte.
type legacyBuckets struct {
	Approvals      []Item `json:"approvals"`
	WriteRuns      []Item `json:"writeRuns"`
	MCPChanges     []Item `json:"mcpChanges"`
	Checks         []Item `json:"checks"`
	Questions      []Item `json:"questions"`
	Blocked        []Item `json:"blocked"`
	Asks           []Item `json:"asks"`
	DraftPRs       []Item `json:"draftPrs"`
	ReviewRequests []Item `json:"reviewRequests"`
	Comments       []Item `json:"comments"`
}

type legacyResponse struct {
	Owner   string         `json:"owner"`
	Buckets legacyBuckets  `json:"buckets"`
	Counts  map[string]int `json:"counts"`
}

func legacyCounts(b legacyBuckets) map[string]int {
	return map[string]int{
		"approval": len(b.Approvals), "write_run": len(b.WriteRuns), "mcp_change": len(b.MCPChanges),
		"check": len(b.Checks), KindQuestion: len(b.Questions), KindBlocked: len(b.Blocked),
		"ask": len(b.Asks), KindDraftPR: len(b.DraftPRs), "review_request": len(b.ReviewRequests),
		"comment": len(b.Comments),
	}
}

// The modules' buckets, as they register them.
var (
	approvals      = moduleapi.InboxBucket{Key: "approvals", Kind: "approval", Order: 10}
	reviewRequests = moduleapi.InboxBucket{Key: "reviewRequests", Kind: "review_request", Order: 90}
	writeRuns      = moduleapi.InboxBucket{Key: "writeRuns", Kind: "write_run", Order: 20}
	mcpChanges     = moduleapi.InboxBucket{Key: "mcpChanges", Kind: "mcp_change", Order: 30}
	checks         = moduleapi.InboxBucket{Key: "checks", Kind: "check", Order: 40}
	comments       = moduleapi.InboxBucket{Key: "comments", Kind: "comment", Order: 100}
	asks           = moduleapi.InboxBucket{Key: "asks", Kind: "ask", Order: 70}
)

type stubSource struct {
	bucket moduleapi.InboxBucket
	items  []Item
	err    error
	delay  time.Duration
	panics bool
	got    *moduleapi.InboxRequest
}

func (s stubSource) Bucket() moduleapi.InboxBucket { return s.bucket }

func (s stubSource) Items(ctx context.Context, req moduleapi.InboxRequest) ([]Item, error) {
	if s.got != nil {
		*s.got = req
	}
	if s.panics {
		panic("source bug")
	}
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			time.Sleep(s.delay)
		}
	}
	return s.items, s.err
}

func item(kind, title string, extra func(*Item)) Item {
	it := Item{Kind: kind, Title: title, Reason: "needs <you> & \"them\"", UpdatedAt: "2026-10-01T09:00:00Z"}
	if extra != nil {
		extra(&it)
	}
	return it
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Every bucket filled — and the null and [] an empty one serializes as — encodes to
// exactly the bytes of the struct the Inbox had before buckets could be registered.
func TestBucketsEncodeLikeTheLegacyStruct(t *testing.T) {
	fixture := legacyBuckets{
		Approvals:      []Item{item("approval", "split me", func(it *Item) { it.Vessel = "v-1" })},
		WriteRuns:      []Item{item("write_run", "replay", func(it *Item) { it.RunID, it.SessionKey = 7, "chat-x" })},
		MCPChanges:     []Item{item("mcp_change", "drive", func(it *Item) { it.ChangeID = 12 })},
		Checks:         []Item{item("check", "nightly", func(it *Item) { it.Extra = map[string]any{"checkId": "r-1"} })},
		Questions:      []Item{item(KindQuestion, "ship it?", nil), item(KindQuestion, "and this?", nil)},
		Blocked:        []Item{item(KindBlocked, "dead end", func(it *Item) { it.Repo, it.Number, it.URL = "o/r", 9, "https://gh/9" })},
		Asks:           []Item{item("ask", "your call", func(it *Item) { it.Extra = map[string]any{"ask": "abc"} })},
		DraftPRs:       []Item{item(KindDraftPR, "draft", func(it *Item) { it.Repo, it.Number = "o/r", 3 })},
		ReviewRequests: []Item{item("review_request", "review me", func(it *Item) { it.Author = "alice" })},
		Comments:       []Item{item("comment", "billing", func(it *Item) { it.Extra = map[string]any{"docId": "doc-1"} })},
	}
	emptyStores := legacyBuckets{MCPChanges: []Item{}, Checks: []Item{}}
	for name, want := range map[string]legacyBuckets{"all filled": fixture, "all empty": {}, "stores on, nothing pending": emptyStores} {
		got := Buckets{
			Questions: want.Questions, Blocked: want.Blocked, DraftPRs: want.DraftPRs,
			// Registration order is not wire order.
			registered: []filled{
				{bucket: comments, items: want.Comments}, {bucket: checks, items: want.Checks},
				{bucket: writeRuns, items: want.WriteRuns}, {bucket: reviewRequests, items: want.ReviewRequests}, {bucket: mcpChanges, items: want.MCPChanges},
				{bucket: approvals, items: want.Approvals}, {bucket: asks, items: want.Asks},
			},
		}
		legacy := marshal(t, legacyResponse{Owner: "a@x", Buckets: want, Counts: legacyCounts(want)})
		current := marshal(t, Response{Owner: "a@x", Buckets: got, Counts: counts(got)})
		if !bytes.Equal(current, legacy) {
			t.Errorf("%s:\n got %s\nwant %s", name, current, legacy)
		}
	}
}

func goldenVessels() []runtime.Object {
	failed := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "v-failed", Namespace: "ns"},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerID: "u-riley", OwnerEmail: "Riley@Example.com"},
		Status:     poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseFailed, Summary: "boom"},
	}
	asking := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "v-ask", Namespace: "ns",
			Annotations: map[string]string{"example.com/ask": "riley@example.com"}},
		Spec:   poseidonv1alpha1.VesselSpec{OwnerID: "u-bob", OwnerEmail: "bob@example.com"},
		Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning, Summary: "needs riley"},
	}
	waiting := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "v-wait", Namespace: "ns"},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerID: "u-riley", OwnerEmail: "riley@example.com", Chat: "own"},
		Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning, Summary: "question",
			Chats: map[string]poseidonv1alpha1.VesselChat{"own": {Activity: poseidonv1alpha1.VesselActivityWaiting, WaitingReason: "approve?"}}},
	}
	return []runtime.Object{failed, asking, waiting}
}

func goldenService(t *testing.T, timeout time.Duration, sources ...moduleapi.InboxSource) *Service {
	t.Helper()
	reg := NewRegistry()
	for _, s := range sources {
		owner := OwnerCore
		switch s.Bucket().Key {
		case "checks":
			owner = "checker"
		case "asks":
			owner = "asker"
		}
		if err := reg.Register(owner, s); err != nil {
			t.Fatal(err)
		}
	}
	reg.Seal()
	k8s := k8stest.NewBuilder().WithRuntimeObjects(goldenVessels()...).Build()
	return New(Config{K8s: k8s, Namespace: "ns", Sources: reg, SourceTimeout: timeout,
		Opens: func(context.Context, string, string) bool { return true }})
}

// A whole Inbox — core's buckets from the cluster, the rest from registered sources —
// is the legacy response byte for byte, and each source sees the request it should.
func TestForMatchesTheLegacyResponse(t *testing.T) {
	var seen moduleapi.InboxRequest
	runItems := []Item{item("write_run", "replay", func(it *Item) { it.RunID = 7 })}
	askItems := []Item{{Kind: "ask", Title: "needs riley", Vessel: "v-ask", Reason: "dm", Extra: map[string]any{"ask": "abc123"}}}
	svc := goldenService(t, time.Second,
		stubSource{bucket: approvals},
		stubSource{bucket: comments},
		stubSource{bucket: reviewRequests},
		stubSource{bucket: writeRuns, items: runItems, got: &seen},
		stubSource{bucket: mcpChanges, items: []Item{}},
		stubSource{bucket: checks, items: []Item{item("", "nightly", nil)}},
		stubSource{bucket: asks, items: askItems},
	)
	viewer := moduleapi.Viewer{Email: "boss@example.com", Surface: moduleapi.SurfaceDashboard}
	got := svc.For(context.Background(), " u-riley ", viewer)

	want := legacyBuckets{
		WriteRuns:  runItems,
		MCPChanges: []Item{},
		Checks:     []Item{item("check", "nightly", nil)},
		Questions:  []Item{{Kind: KindQuestion, Title: "question", Vessel: "v-wait", Reason: "approve?"}},
		Blocked:    []Item{{Kind: KindBlocked, Title: "boom", Vessel: "v-failed", Reason: "session failed"}},
		Asks:       askItems,
	}
	legacy := marshal(t, legacyResponse{Owner: "u-riley", Buckets: want, Counts: legacyCounts(want)})
	if current := marshal(t, got); !bytes.Equal(current, legacy) {
		t.Fatalf("got  %s\nwant %s", current, legacy)
	}
	if seen.Owner != "u-riley" || seen.Viewer != viewer || len(seen.Vessels) != 3 {
		t.Fatalf("source saw %+v", seen)
	}
	titles := map[string]string{}
	for _, v := range seen.Vessels {
		titles[v.Name] = v.Title + "|" + v.OwnerID
	}
	if titles["v-failed"] != "boom|u-riley" || titles["v-ask"] != "needs riley|u-bob" {
		t.Fatalf("source saw vessels %v", titles)
	}
}

// A switched-off module registers nothing: its key leaves buckets and its kind counts.
func TestAnUnregisteredBucketIsAbsent(t *testing.T) {
	svc := goldenService(t, time.Second, stubSource{bucket: writeRuns}, stubSource{bucket: comments})
	raw := marshal(t, svc.For(context.Background(), "u-riley", moduleapi.Viewer{}))
	var resp struct {
		Buckets map[string]json.RawMessage `json:"buckets"`
		Counts  map[string]int             `json:"counts"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.Buckets["checks"]; ok {
		t.Errorf("buckets has checks with no source registered: %s", raw)
	}
	if _, ok := resp.Counts["check"]; ok {
		t.Errorf("counts has check with no source registered: %s", raw)
	}
	if _, ok := resp.Buckets["reviewRequests"]; ok {
		t.Errorf("buckets has reviewRequests with the github module off: %s", raw)
	}
	if len(resp.Buckets) != 5 || len(resp.Counts) != 5 || string(resp.Buckets["writeRuns"]) != "null" {
		t.Errorf("want core's three plus writeRuns and comments: %s", raw)
	}
	if !strings.Contains(string(raw), `"buckets":{"writeRuns":null,"questions"`) {
		t.Errorf("buckets out of order: %s", raw)
	}
}

// A source that is slow, fails or panics nulls its own bucket and nothing else.
func TestAFailingSourceOnlyNullsItsBucket(t *testing.T) {
	slowItems := []Item{item("check", "too late", nil)}
	svc := goldenService(t, 50*time.Millisecond,
		stubSource{bucket: checks, items: slowItems, delay: 300 * time.Millisecond},
		stubSource{bucket: mcpChanges, err: errors.New("db down")},
		stubSource{bucket: comments, panics: true},
		stubSource{bucket: writeRuns, items: []Item{item("", "fine", nil)}},
	)
	start := time.Now()
	resp := svc.For(context.Background(), "u-riley", moduleapi.Viewer{})
	if waited := time.Since(start); waited > 250*time.Millisecond {
		t.Fatalf("For waited %v on a source past its deadline", waited)
	}
	for _, key := range []string{"checks", "mcpChanges", "comments"} {
		if items, ok := resp.Buckets.Get(key); !ok || items != nil {
			t.Errorf("%s = %#v (present %v), want null", key, items, ok)
		}
	}
	if items, _ := resp.Buckets.Get("writeRuns"); len(items) != 1 || items[0].Kind != "write_run" {
		t.Errorf("writeRuns = %+v, want its one item stamped with the bucket's kind", items)
	}
	if len(resp.Buckets.Blocked) != 1 || len(resp.Buckets.Questions) != 1 {
		t.Errorf("core buckets suffered from a failing source: %+v", resp.Buckets)
	}
	if resp.Counts["check"] != 0 || resp.Counts["write_run"] != 1 {
		t.Errorf("counts = %v", resp.Counts)
	}
}

// A bucket must not share a Key, Kind or Order with core's or another's, and nothing
// joins once the registry is sealed.
func TestRegistryRefusesCollisions(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register("runs", stubSource{bucket: writeRuns}); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]moduleapi.InboxBucket{
		"core key":     {Key: "questions", Kind: "x", Order: 11},
		"core kind":    {Key: "x", Kind: "blocked", Order: 11},
		"core order":   {Key: "x", Kind: "x", Order: 80},
		"taken key":    {Key: "writeRuns", Kind: "x", Order: 11},
		"taken kind":   {Key: "x", Kind: "write_run", Order: 11},
		"taken order":  {Key: "x", Kind: "x", Order: 20},
		"blank key":    {Kind: "x", Order: 11},
		"no order":     {Key: "x", Kind: "x"},
		"blank kind":   {Key: "x", Order: 11},
		"order <= 0":   {Key: "x", Kind: "x", Order: -1},
		"spaces only ": {Key: " ", Kind: "x", Order: 11},
	} {
		if err := reg.Register("mod", stubSource{bucket: b}); err == nil {
			t.Errorf("%s: %+v was registered", name, b)
		}
		if err := reg.Check(b); err == nil {
			t.Errorf("%s: Check(%+v) passed", name, b)
		}
	}
	if err := reg.Register("mod", stubSource{bucket: mcpChanges}); err != nil {
		t.Fatal(err)
	}
	reg.Drop("mod")
	if got := reg.snapshot(); len(got) != 1 || got[0].owner != "runs" {
		t.Fatalf("after Drop: %+v", got)
	}
	reg.Seal()
	if err := reg.Register("mod", stubSource{bucket: mcpChanges}); !errors.Is(err, ErrSealed) {
		t.Fatalf("Register after Seal = %v", err)
	}
}
