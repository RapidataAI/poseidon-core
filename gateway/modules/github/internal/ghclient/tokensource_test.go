package ghclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTokenSourcePicksTheOwner(t *testing.T) {
	var sent atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/graphql"):
			_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{"id":"PR_1"}}}}`))
		case strings.HasSuffix(r.URL.Path, "/members"):
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	// The client's base path is stripped before the owner is read, as on GitHub Enterprise.
	base := srv.URL + "/api/v3"
	c := NewWithSource(func(_ context.Context, owner string) (string, error) {
		if owner == "nowhere" {
			return "", ErrNoCredential
		}
		return "tok-" + owner, nil
	}, "home", base, srv.Client())
	ctx := context.Background()

	for _, tc := range []struct {
		name    string
		call    func() error
		want    string
		wantErr error
	}{
		{name: "repo path", want: "tok-acme",
			call: func() error { _, err := c.GetPullRequest(ctx, "acme/widgets", 1); return err }},
		{name: "org path", want: "tok-team-org",
			call: func() error { _, err := c.ListTeamMembers(ctx, "team-org", "devs"); return err }},
		{name: "graphql carries the repo's owner", want: "tok-gql",
			call: func() error { _, err := c.MergeState(ctx, "gql/r", 1); return err }},
		{name: "a path naming no owner goes as the default", want: "tok-home",
			call: func() error {
				req, err := c.newGetRequest(ctx, base+"/search/issues?q=x")
				if err == nil {
					err = c.do(req, nil)
				}
				return err
			}},
		{name: "an owner without a credential sends nothing", wantErr: ErrNoCredential,
			call: func() error { _, err := c.GetPullRequest(ctx, "nowhere/r", 1); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent.Store("")
			err := tc.call()
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got := sent.Load().(string); tc.want != "" && got != "Bearer "+tc.want || tc.want == "" && got != "" {
				t.Fatalf("Authorization = %q, want %q", got, tc.want)
			}
		})
	}

	for raw, want := range map[string]string{
		"https://raw.githubusercontent.com/acme/widgets/main/a.png": "acme",
		"https://github.com/user-attachments/assets/abc":            "",
	} {
		u, _ := url.Parse(raw)
		if got := imageOwner(u); got != want {
			t.Errorf("imageOwner(%s) = %q, want %q", raw, got, want)
		}
	}
}
