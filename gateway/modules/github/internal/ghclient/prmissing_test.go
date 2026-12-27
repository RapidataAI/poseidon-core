package ghclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A 404 is remembered per ref; a 5xx must stay retryable.
func TestGetPullRequestMissMemo(t *testing.T) {
	cases := []struct {
		name   string
		status int
		refs   []int
		want   int
	}{
		{"a 404 is remembered", http.StatusNotFound, []int{999, 999, 999, 999, 999}, 1},
		{"one memo per ref", http.StatusNotFound, []int{999, 1000, 999, 1000}, 2},
		{"a 5xx is not remembered", http.StatusInternalServerError, []int{12, 12, 12}, 3},
	}
	for _, tc := range cases {
		var calls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(tc.status)
		}))
		c := New("token", srv.URL, srv.Client())
		for _, n := range tc.refs {
			_, err := c.GetPullRequest(context.Background(), "acme/repo", n)
			if errors.Is(err, ErrNotFound) != (tc.status == http.StatusNotFound) || err == nil {
				t.Fatalf("%s: error = %v", tc.name, err)
			}
		}
		srv.Close()
		if calls != tc.want {
			t.Errorf("%s: GitHub calls = %d, want %d", tc.name, calls, tc.want)
		}
	}
}

func TestGetPullRequestWidensTheWindowPerConsecutiveMiss(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := New("token", srv.URL, srv.Client())
	age := func() {
		c.missingMu.Lock()
		defer c.missingMu.Unlock()
		e := c.missingPR[prKey("acme/repo", 999)]
		e.at = e.at.Add(-missingPRTTL - time.Second)
		c.missingPR[prKey("acme/repo", 999)] = e
	}
	probe := func() {
		if _, err := c.GetPullRequest(context.Background(), "acme/repo", 999); !errors.Is(err, ErrNotFound) {
			t.Fatalf("GetPullRequest error = %v, want ErrNotFound", err)
		}
	}

	probe()
	age()
	probe()
	if calls != 2 {
		t.Fatalf("GitHub calls = %d after one base TTL, want 2", calls)
	}
	// Two consecutive misses have earned a window of 2*missingPRTTL, so ageing
	// by one base TTL must no longer let a request through.
	age()
	probe()
	if calls != 2 {
		t.Errorf("GitHub calls = %d, want 2 (the second miss must earn a wider window)", calls)
	}
}

func TestGetPullRequestForgetsTheMissOnceThePRExists(t *testing.T) {
	var found bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !found {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"state":"open","title":"t","html_url":"u","head":{"sha":"s"}}`))
	}))
	defer srv.Close()

	c := New("token", srv.URL, srv.Client())
	if _, err := c.GetPullRequest(context.Background(), "acme/repo", 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetPullRequest error = %v, want ErrNotFound", err)
	}
	found = true
	c.missingMu.Lock()
	e := c.missingPR[prKey("acme/repo", 999)]
	e.at = e.at.Add(-missingPRTTL - time.Second)
	c.missingPR[prKey("acme/repo", 999)] = e
	c.missingMu.Unlock()

	if _, err := c.GetPullRequest(context.Background(), "acme/repo", 999); err != nil {
		t.Fatalf("GetPullRequest error = %v, want success", err)
	}
	c.missingMu.Lock()
	_, still := c.missingPR[prKey("acme/repo", 999)]
	c.missingMu.Unlock()
	if still {
		t.Error("miss memo survived a successful fetch; the miss count is no longer consecutive")
	}
}

func TestMissingPRTTLForCapsAndStartsAtBase(t *testing.T) {
	for _, tc := range []struct {
		failures int
		want     time.Duration
	}{{0, missingPRTTL}, {1, missingPRTTL}, {2, 2 * missingPRTTL}, {3, 4 * missingPRTTL}, {99, maxMissingPRTTL}} {
		if got := missingPRTTLFor(tc.failures); got != tc.want {
			t.Errorf("missingPRTTLFor(%d) = %v, want %v", tc.failures, got, tc.want)
		}
	}
}
