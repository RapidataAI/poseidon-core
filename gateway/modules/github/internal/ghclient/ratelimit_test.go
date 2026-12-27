package ghclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestExhaustedBudgetPausesEveryCallUntilReset(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	c := New("token", srv.URL, srv.Client())
	if _, err := c.GetPullRequest(context.Background(), "acme/repo", 1); err == nil || errors.Is(err, ErrRateLimited) ||
		errors.Is(err, ErrForbidden) {
		t.Fatalf("first call error = %v, want GitHub's 403, not read as a permission refusal", err)
	}
	if _, err := c.FileContent(context.Background(), "acme/repo", "main", "a.json"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("FileContent error = %v, want ErrRateLimited", err)
	}
	if _, err := c.GetPullRequest(context.Background(), "acme/other", 2); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("GetPullRequest error = %v, want ErrRateLimited", err)
	}
	if calls != 1 {
		t.Errorf("GitHub calls = %d, want 1 (calls after the 403 must not reach GitHub)", calls)
	}
}

// A 403 with budget left is a permission refusal and must not pause the client.
func TestRateLimitResponsesPauseTheClient(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		status  int
		want    int
	}{
		{"Retry-After", map[string]string{"Retry-After": "30"}, http.StatusTooManyRequests, 1},
		{"forbidden with budget left", map[string]string{"X-RateLimit-Remaining": "4000"}, http.StatusForbidden, 3},
	}
	for _, tc := range cases {
		var calls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			for k, v := range tc.headers {
				w.Header().Set(k, v)
			}
			w.WriteHeader(tc.status)
		}))
		c := New("token", srv.URL, srv.Client())
		for i := range 3 {
			_, err := c.GetPullRequest(context.Background(), "acme/repo", 1)
			if paused := errors.Is(err, ErrRateLimited); paused != (i > 0 && tc.want == 1) {
				t.Fatalf("%s call %d: error = %v", tc.name, i, err)
			}
			if tc.want == 3 && !errors.Is(err, ErrForbidden) {
				t.Fatalf("%s: error = %v, want ErrForbidden", tc.name, err)
			}
		}
		srv.Close()
		if calls != tc.want {
			t.Errorf("%s: GitHub calls = %d, want %d", tc.name, calls, tc.want)
		}
	}
}

func TestPauseEndsAtReset(t *testing.T) {
	c := New("token", "http://unused", nil)
	c.pauseUntil(time.Now().Add(-time.Second))
	if until := c.rateLimitedUntil(); time.Now().Before(until) {
		t.Fatalf("pause until %s is still active, want an elapsed reset to let calls through", until)
	}
	c.pauseUntil(time.Now().Add(48 * time.Hour))
	if until := c.rateLimitedUntil(); until.After(time.Now().Add(maxRateLimitPause)) {
		t.Errorf("pause until %s exceeds the %s cap", until, maxRateLimitPause)
	}
}
