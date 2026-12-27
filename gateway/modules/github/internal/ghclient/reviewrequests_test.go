package ghclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestReviewRequestsFor(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query().Get("q")
		_, _ = w.Write([]byte(`{"items":[
			{"number":7,"title":"t","html_url":"https://github.com/o/r/pull/7","repository_url":"https://api.github.com/repos/o/r","user":{"login":"a"}},
			{"number":8,"repository_url":"nonsense"}]}`))
	}))
	defer srv.Close()
	got, err := New("tok", srv.URL, srv.Client()).ReviewRequestsFor(context.Background(), "Reviewer")
	if err != nil {
		t.Fatal(err)
	}
	want := []RequestedReview{{Repo: "o/r", Number: 7, Title: "t", URL: "https://github.com/o/r/pull/7", Author: "a"}}
	if !reflect.DeepEqual(got, want) || query != "is:pr is:open archived:false user-review-requested:Reviewer" {
		t.Errorf("ReviewRequestsFor = %+v (q %q), want %+v", got, query, want)
	}
}
