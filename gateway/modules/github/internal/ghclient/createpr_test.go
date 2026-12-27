package ghclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreatePullRequest(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody NewPullRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"number": 42, "html_url": "https://github.com/acme/repo/pull/42", "draft": true}`))
	}))
	defer srv.Close()

	c := New("user-pat", srv.URL, nil)
	got, err := c.CreatePullRequest(context.Background(), "acme/repo", NewPullRequest{
		Title: "feat(x): do it", Body: "the body", Head: "feat(x)/do-it", Base: "main", Draft: true,
	})
	if err != nil {
		t.Fatalf("CreatePullRequest: %v", err)
	}
	if gotPath != "POST /repos/acme/repo/pulls" {
		t.Errorf("request = %q, want POST /repos/acme/repo/pulls", gotPath)
	}
	if gotAuth != "Bearer user-pat" {
		t.Errorf("Authorization = %q, want the constructing token", gotAuth)
	}
	if !gotBody.Draft || gotBody.Head != "feat(x)/do-it" || gotBody.Base != "main" {
		t.Errorf("posted body = %+v, want draft head/base preserved", gotBody)
	}
	if got.Number != 42 || got.URL != "https://github.com/acme/repo/pull/42" || !got.Draft {
		t.Errorf("created = %+v, want number 42 / html_url / draft", got)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		w.Write([]byte(`{"message": "Validation Failed"}`))
	}))
	defer failing.Close()
	srv = failing
	c = New("user-pat", srv.URL, nil)
	if _, err := c.CreatePullRequest(context.Background(), "acme/repo", NewPullRequest{
		Title: "t", Head: "h", Base: "b",
	}); err == nil {
		t.Error("expected an error for a 422 response")
	}

	// Missing required fields fail before any network call.
	if _, err := c.CreatePullRequest(context.Background(), "acme/repo", NewPullRequest{Title: "t"}); err == nil {
		t.Error("expected an error for a missing head/base")
	}
	if _, err := New("", srv.URL, nil).CreatePullRequest(context.Background(), "acme/repo", NewPullRequest{
		Title: "t", Head: "h", Base: "b",
	}); err == nil {
		t.Error("expected an error for an empty token")
	}
}

func TestRemoveReviewRequest(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string][]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + strings.Join(body["reviewers"], ",")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	if err := New("user-pat", srv.URL, nil).RemoveReviewRequest(context.Background(), "acme/repo", 7, "alice"); err != nil {
		t.Fatalf("RemoveReviewRequest: %v", err)
	}
	if want := "DELETE /repos/acme/repo/pulls/7/requested_reviewers Bearer user-pat alice"; got != want {
		t.Errorf("request = %q, want %q", got, want)
	}
}

func TestAddLabels(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string][]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + strings.Join(body["labels"], ",")
		w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	c := New("user-pat", srv.URL, nil)
	if err := c.AddLabels(context.Background(), "acme/repo", 7, []string{"schema-approved"}); err != nil {
		t.Fatalf("AddLabels: %v", err)
	}
	if want := "POST /repos/acme/repo/issues/7/labels Bearer user-pat schema-approved"; got != want {
		t.Errorf("request = %q, want %q", got, want)
	}
	if err := c.AddLabels(context.Background(), "acme/repo", 7, nil); err == nil {
		t.Error("expected an error for no labels")
	}
}
