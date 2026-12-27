package webhook

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

const (
	triageRepo = "example-org/example-backend"
	triageSHA  = "abc123"
)

type fakeRenovateGitHub struct {
	prs          []RenovatePR
	commitAuthor string
	owners       RenovateOwners
	listCalls    atomic.Int32
}

func (f *fakeRenovateGitHub) PullRequestsForCommit(context.Context, string, string) ([]RenovatePR, error) {
	f.listCalls.Add(1)
	return f.prs, nil
}

func (f *fakeRenovateGitHub) CommitAuthorLogin(context.Context, string, string) (string, error) {
	return f.commitAuthor, nil
}

func (f *fakeRenovateGitHub) RenovateOwners(context.Context, string) (RenovateOwners, error) {
	return f.owners, nil
}

// fakeLedger mirrors the renovate_triages claim semantics in memory.
type fakeLedger struct {
	mu       sync.Mutex
	sessions map[int]int
	lastSHA  map[int]string
	vessel   map[int]string
}

func newFakeLedger() *fakeLedger {
	return &fakeLedger{sessions: map[int]int{}, lastSHA: map[int]string{}, vessel: map[int]string{}}
}

func (l *fakeLedger) Claim(_ context.Context, _ string, n int, sha string, maxSessions int) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sessions[n] >= maxSessions || l.lastSHA[n] == sha {
		return false, nil
	}
	l.sessions[n]++
	l.lastSHA[n], l.vessel[n] = sha, ""
	return true, nil
}

func (l *fakeLedger) Release(_ context.Context, _ string, n int, sha string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lastSHA[n] == sha && l.vessel[n] == "" {
		l.sessions[n]--
		l.lastSHA[n] = ""
	}
	return nil
}

func (l *fakeLedger) Bind(_ context.Context, _ string, n int, _, v string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.vessel[n] = v
	return nil
}

func (l *fakeLedger) LastVessel(_ context.Context, _ string, n int) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.vessel[n], nil
}

type spawnRecord struct{ prompt, ownerID string }

type triageFixture struct {
	h         *Handler
	triage    *RenovateTriage
	gh        *fakeRenovateGitHub
	ledger    *fakeLedger
	mu        sync.Mutex
	spawns    []spawnRecord
	reachable map[string]bool
}

func newTriageFixture(t *testing.T) *triageFixture {
	t.Helper()
	f := &triageFixture{
		gh: &fakeRenovateGitHub{
			prs: []RenovatePR{{
				Number: 5494, State: "open", Author: "acme-renovate[bot]", Title: "chore(deps): update meziantou.analyzer",
				URL: "https://github.com/" + triageRepo + "/pull/5494", HeadRef: "renovate/meziantou.analyzer-3.x", HeadSHA: triageSHA,
			}},
			commitAuthor: "acme-renovate[bot]",
			owners:       RenovateOwners{Reviewers: []string{"bob", "alice"}},
		},
		ledger:    newFakeLedger(),
		reachable: map[string]bool{},
	}
	spawn := func(_ context.Context, prompt, ownerID string) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.spawns = append(f.spawns, spawnRecord{prompt, ownerID})
		return fmt.Sprintf("triage-%d", len(f.spawns)), nil
	}
	f.triage = &RenovateTriage{
		GitHub:    f.gh,
		BotLogins: []string{"acme-renovate[bot]", "acme-release[bot]"},
		Ledger:    f.ledger,
		Spawn:     spawn,
		Identity:  stubIdentity{"alice": "u-alice", "bob": "u-bob"},
		SessionReachable: func(_ context.Context, v string) bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.reachable[v]
		},
		DefaultOwner: func(context.Context) (string, bool) { return "u-default", true },
	}
	// The webhook publishes check suites on the VCS bus, where the triage subscribes.
	bus := vcsbus.New()
	bus.OnCheckSuiteCompleted(f.triage.CheckSuiteCompleted)
	f.h = NewHandler(testSecret, "", spawn, nil)
	f.h.CheckSuites = bus
	return f
}

func (f *triageFixture) spawned() []spawnRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.spawns)
}

func suiteBody(conclusion, sha string, prNumbers ...int) []byte {
	prs := make([]string, 0, len(prNumbers))
	for _, n := range prNumbers {
		prs = append(prs, fmt.Sprintf(`{"number":%d}`, n))
	}
	return []byte(fmt.Sprintf(`{
		"action":"completed",
		"check_suite":{"head_sha":%q,"conclusion":%q,"app":{"name":"GitHub Actions"},"pull_requests":[%s]},
		"repository":{"full_name":%q}
	}`, sha, conclusion, strings.Join(prs, ","), triageRepo))
}

// deliver posts a check_suite event and waits for the background pool to drain.
func (f *triageFixture) deliver(t *testing.T, body []byte) {
	t.Helper()
	post(t, f.h, "check_suite", string(body), sign(body))
	deadline := time.Now().Add(2 * time.Second)
	for f.h.pool.InFlight() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("background triage did not finish")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestRenovateFailureSpawnsOneTriageOwnedByReviewer(t *testing.T) {
	f := newTriageFixture(t)
	body := suiteBody("failure", triageSHA, 5494)
	f.deliver(t, body)
	// A second workflow's suite failing on the same commit must not spawn again.
	f.deliver(t, body)

	got := f.spawned()
	if len(got) != 1 {
		t.Fatalf("spawns = %d, want 1", len(got))
	}
	if got[0].ownerID != "u-bob" {
		t.Fatalf("owner = %s, want the first linked reviewer", got[0].ownerID)
	}
	for _, want := range []string{"#5494", "acme-renovate[bot]", "in a PR of its own", "bob, alice", triageSHA} {
		if !strings.Contains(got[0].prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, got[0].prompt)
		}
	}
	if v, _ := f.ledger.LastVessel(context.Background(), triageRepo, 5494); v != "triage-1" {
		t.Fatalf("ledger vessel = %q, want triage-1", v)
	}
}

// Each row is a failing or finished suite with the number of sessions the triage may spawn for it,
// without spending budget it did not use, while CI status still refreshes.
func TestRenovateTriageSpawns(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(*triageFixture)
		deliver   func(*testing.T, *triageFixture)
		spawns    int
		noGitHub  bool // GitHub is never consulted
		noBudget  bool // no claim is left on PR 5494
		refreshed bool // RefreshCI still heard the suite
	}{
		{name: "human PR", setup: func(f *triageFixture) { f.gh.prs[0].Author, f.gh.commitAuthor = "alice", "alice" }},
		{name: "PR author not listed", setup: func(f *triageFixture) { f.gh.prs[0].Author = "other[bot]" }},
		{name: "second listed bot", spawns: 1, setup: func(f *triageFixture) {
			f.gh.prs[0].Author, f.gh.commitAuthor = "acme-release[bot]", "acme-release[bot]"
		}},
		{name: "green, cancelled, neutral or skipped suite", noGitHub: true, refreshed: true,
			deliver: func(t *testing.T, f *triageFixture) {
				for _, c := range []string{"success", "cancelled", "neutral", "skipped"} {
					f.deliver(t, suiteBody(c, triageSHA, 5494))
				}
			}},
		{name: "check run, and a suite without a PR", noGitHub: true, deliver: func(t *testing.T, f *triageFixture) {
			f.deliver(t, suiteBody("failure", triageSHA))
			body := []byte(`{"action":"completed","check_run":{"head_sha":"abc123","conclusion":"failure"},"repository":{"full_name":"example-org/example-backend"}}`)
			post(t, f.h, "check_run", string(body), sign(body))
		}},
		{name: "budget exhausted", spawns: MaxRenovateTriages, deliver: func(t *testing.T, f *triageFixture) {
			for i, sha := range []string{"sha-1", "sha-2", "sha-3"} {
				f.gh.prs[0].HeadSHA = sha
				f.deliver(t, suiteBody("failure", sha, 5494))
				f.mu.Lock()
				f.reachable[fmt.Sprintf("triage-%d", i+1)] = false
				f.mu.Unlock()
			}
		}},
		{name: "head commit not a bot's", noBudget: true, setup: func(f *triageFixture) { f.gh.commitAuthor = "poseidon-bot" }},
		{name: "rebuilt branch, first session still reachable", spawns: 1, deliver: func(t *testing.T, f *triageFixture) {
			f.deliver(t, suiteBody("failure", triageSHA, 5494))
			f.mu.Lock()
			f.reachable["triage-1"] = true
			f.mu.Unlock()
			f.gh.prs[0].HeadSHA = "rebased"
			f.deliver(t, suiteBody("failure", "rebased", 5494))
		}},
		{name: "superseded head", setup: func(f *triageFixture) { f.gh.prs[0].HeadSHA = "newer" }},
		{name: "spawn fails, claim released", noBudget: true, setup: func(f *triageFixture) {
			f.triage.Spawn = func(context.Context, string, string) (string, error) { return "", fmt.Errorf("no credentials") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTriageFixture(t)
			var refreshed atomic.Int32
			f.h.LinkCommitCI = func(_ context.Context, ev moduleapi.CommitCIEvent) error {
				if tc.refreshed && ev.SHA != triageSHA {
					t.Errorf("LinkCommitCI sha = %q, want %q", ev.SHA, triageSHA)
				}
				refreshed.Add(1)
				return nil
			}
			if tc.setup != nil {
				tc.setup(f)
			}
			if tc.deliver != nil {
				tc.deliver(t, f)
			} else {
				f.deliver(t, suiteBody("failure", triageSHA, 5494))
			}
			if n := len(f.spawned()); n != tc.spawns {
				t.Errorf("spawns = %d, want %d", n, tc.spawns)
			}
			if n := f.gh.listCalls.Load(); tc.noGitHub && n != 0 {
				t.Errorf("GitHub consulted %d times", n)
			}
			if tc.noBudget && f.ledger.sessions[5494] != 0 {
				t.Errorf("budget = %d, want none consumed", f.ledger.sessions[5494])
			}
			if tc.refreshed && refreshed.Load() == 0 {
				t.Error("RefreshCI not called with the triage wired")
			}
		})
	}
}

func TestResolveTriageOwner(t *testing.T) {
	id := stubIdentity{"alice": "u-alice", "bob": "u-bob"}
	def := func(context.Context) (string, bool) { return "u-default", true }
	cases := []struct {
		name       string
		owners     RenovateOwners
		wantID     string
		wantReview []string
		wantOK     bool
	}{
		{"reviewers first linked", RenovateOwners{Reviewers: []string{"stranger", "alice"}}, "u-alice", []string{"stranger", "alice"}, true},
		{"assignees fallback", RenovateOwners{Assignees: []string{"bob"}}, "u-bob", []string{"bob"}, true},
		{"unlinked reviewers fall through to assignees", RenovateOwners{Reviewers: []string{"stranger"}, Assignees: []string{"alice"}}, "u-alice", []string{"stranger"}, true},
		{"codeowners fallback skips teams", RenovateOwners{CodeOwners: []string{"example-org/platform", "alice"}}, "u-alice", []string{"example-org/platform", "alice"}, true},
		{"default owner", RenovateOwners{}, "u-default", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := resolveTriageOwner(context.Background(), c.owners, id, def)
			if ok != c.wantOK || got.ID != c.wantID || !slices.Equal(got.Reviewers, c.wantReview) {
				t.Fatalf("got %+v ok=%v, want owner %s reviewers %v", got, ok, c.wantID, c.wantReview)
			}
		})
	}
	if _, ok := resolveTriageOwner(context.Background(), RenovateOwners{}, id, nil); ok {
		t.Fatal("no owner and no default must refuse")
	}
}

func TestParseRenovateOwnersJSON5(t *testing.T) {
	raw := []byte(`{
  // who reviews
  $schema: 'https://docs.renovatebot.com/renovate-schema.json',
  reviewers: ['@alice', "team:platform", /* inline */ 'it\'s',],
  "assignees": ["bob"], // trailing
  description: "a // not a comment",
}`)
	rev, asg, err := ParseRenovateOwners(raw, "example-org")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rev, []string{"alice", "example-org/platform", "it's"}) || !slices.Equal(asg, []string{"bob"}) {
		t.Fatalf("reviewers=%v assignees=%v", rev, asg)
	}
}

func TestParseCodeOwnersDefault(t *testing.T) {
	raw := []byte("# owners\n* @old\n/docs/ @docs-team\n*   @bob  @example-org/platform ops@example.com # comment\n")
	if got := ParseCodeOwnersDefault(raw); !slices.Equal(got, []string{"bob", "example-org/platform"}) {
		t.Fatalf("got %v", got)
	}
}

func TestLoadRenovateOwnersFallsBackAcrossFiles(t *testing.T) {
	files := map[string]string{
		".github/renovate.json": `{"extends":["config:recommended"]}`,
		"CODEOWNERS":            "* @alice\n",
	}
	read := func(_ context.Context, _, path string) ([]byte, error) {
		if s, ok := files[path]; ok {
			return []byte(s), nil
		}
		return nil, fmt.Errorf("not found")
	}
	o, err := LoadRenovateOwners(context.Background(), read, "example-org/example-contracts")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Reviewers) != 0 || !slices.Equal(o.CodeOwners, []string{"alice"}) {
		t.Fatalf("owners = %+v", o)
	}
}
