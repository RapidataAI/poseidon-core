package webhook

import (
	"context"
	"net/http"
	"os"
	"reflect"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type stubCheckSuitePublisher struct {
	hears bool
	onEv  func(moduleapi.CheckSuiteEvent)
}

func (s stubCheckSuitePublisher) HearsCheckSuites() bool { return s.hears }
func (s stubCheckSuitePublisher) PublishCheckSuiteCompleted(_ context.Context, ev moduleapi.CheckSuiteEvent) error {
	s.onEv(ev)
	return nil
}

// Completed check_run and check_suite webhooks reach LinkCommitCI and CheckSuites on the VCS bus.
func TestCompletedCheckRunsAndSuitesReachBusHooks(t *testing.T) {
	body, err := os.ReadFile("../testdata/check_run_visual_completed.json")
	if err != nil {
		t.Fatal(err)
	}
	h, r := newHarness("", false)
	h.CheckSuites = stubCheckSuitePublisher{
		hears: true,
		onEv:  func(ev moduleapi.CheckSuiteEvent) { r.add(ev) },
	}

	if w := post(t, h, "check_run", string(body), sign(body)); w.Code != http.StatusAccepted {
		t.Fatalf("check_run = %d, want 202", w.Code)
	}
	wantCI := moduleapi.CommitCIEvent{
		Provider: "github", Repo: "example-org/widgets",
		SHA: "0123456789abcdef0123456789abcdef01234567", Kind: "check_run",
		Name: "visual (widgets)", Status: "completed", Conclusion: "success",
		SuiteID: 3001, PRNumbers: []int{42},
	}
	gotCI := of[moduleapi.CommitCIEvent](r.settle(has[moduleapi.CommitCIEvent](1)))
	if len(gotCI) != 1 || !reflect.DeepEqual(gotCI[0], wantCI) {
		t.Fatalf("CommitCIEvent got %+v\nwant %+v", gotCI, wantCI)
	}

	suite := []byte(`{"action":"completed","check_suite":{"id":3001,"head_sha":"1d6d","status":"completed",
		"conclusion":"success","app":{"slug":"github-actions","name":"GitHub Actions"},"pull_requests":[{"number":7}]},
		"repository":{"full_name":"example-org/widgets"}}`)
	if w := post(t, h, "check_suite", string(suite), sign(suite)); w.Code != http.StatusAccepted {
		t.Fatalf("check_suite = %d, want 202", w.Code)
	}
	gotSuite := of[moduleapi.CheckSuiteEvent](r.settle(has[moduleapi.CheckSuiteEvent](1)))
	wantSuite := moduleapi.CheckSuiteEvent{
		Provider: "github", Repo: "example-org/widgets", SHA: "1d6d",
		Conclusion: "success", App: "GitHub Actions", PRNumbers: []int{7},
	}
	if len(gotSuite) != 1 || !reflect.DeepEqual(gotSuite[0], wantSuite) {
		t.Fatalf("CheckSuiteEvent got %+v\nwant %+v", gotSuite, wantSuite)
	}
}
