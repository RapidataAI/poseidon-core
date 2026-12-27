package ghclient

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestMergeableWord(t *testing.T) {
	boolp := func(b bool) *bool { return &b }
	cases := []struct {
		name      string
		state     string
		mergeable *bool
		want      string
	}{
		{"dirty is the only conflict", "dirty", nil, "conflicting"},
		{"dirty wins over a stale true bool", "dirty", boolp(true), "conflicting"},
		{"clean is mergeable", "clean", nil, "mergeable"},
		{"blocked is a policy gate, not a conflict", "blocked", nil, "mergeable"},
		{"behind is not a conflict", "behind", nil, "mergeable"},
		{"unstable (red CI) is not a conflict", "unstable", nil, "mergeable"},
		{"state cased differently still matches", "DIRTY", nil, "conflicting"},
		{"unknown state falls back to the bool: true", "unknown", boolp(true), "mergeable"},
		{"unknown state falls back to the bool: false", "unknown", boolp(false), "conflicting"},
		{"unknown with no bool stays unknown", "unknown", nil, ""},
		{"empty with no bool stays unknown (async, retry)", "", nil, ""},
		{"empty state, false bool is a conflict", "", boolp(false), "conflicting"},
	}
	for _, c := range cases {
		if got := mergeableWord(c.state, c.mergeable); got != c.want {
			t.Errorf("%s: mergeableWord(%q, %v) = %q, want %q", c.name, c.state, c.mergeable, got, c.want)
		}
	}
}

func TestNormalizePRState(t *testing.T) {
	cases := []struct {
		state  string
		merged bool
		want   string
	}{
		{"open", false, "open"},
		{"closed", false, "closed"},
		{"closed", true, "merged"},
		{"open", true, "merged"}, // merged flag dominates even if state lags
		{"OPEN", false, "open"},
	}
	for _, c := range cases {
		if got := normalizePRState(c.state, c.merged); got != c.want {
			t.Errorf("normalizePRState(%q, %v) = %q, want %q", c.state, c.merged, got, c.want)
		}
	}
}

func TestAggregateCIState(t *testing.T) {
	run := func(name, status, conclusion string) checkRun {
		return checkRun{Name: name, Status: status, Conclusion: conclusion}
	}
	st := func(context, state, description string) commitStatus {
		return commitStatus{Context: context, State: state, Description: description}
	}
	const schemaAsk = "Apply the schema-approved label to acknowledge changes."
	const docsAsk = "2 over budget — trim, or add the docs-approved label"
	cases := []struct {
		name     string
		runs     []checkRun
		statuses []commitStatus
		want     string
		labels   []string // each check's NeedsLabel, in ciChecks order
	}{
		{"no signal at all", nil, nil, "", nil},
		{"all success", []checkRun{run("a", "completed", "success"), run("b", "completed", "success")}, nil, "success", []string{"", ""}},
		{"one failure dominates a success", []checkRun{run("a", "completed", "success"), run("b", "completed", "failure")}, nil, "failure", nil},
		{"failure dominates a still-running job", []checkRun{run("a", "completed", "failure"), run("b", "in_progress", "")}, nil, "failure", nil},
		{"running job with no failure is pending", []checkRun{run("a", "completed", "success"), run("b", "queued", "")}, nil, "pending", nil},
		{"timed_out counts as failure", []checkRun{run("a", "completed", "timed_out")}, nil, "failure", nil},
		{"neutral/skipped/cancelled do not move the needle", []checkRun{run("a", "completed", "neutral"), run("b", "completed", "skipped"), run("c", "completed", "cancelled")}, nil, "", nil},
		{"pending context is pending", nil, []commitStatus{st("ctx", "pending", "")}, "pending", nil},
		{"error context is failure", nil, []commitStatus{st("ctx", "error", "")}, "failure", []string{""}},
		{"check-run failure beats a success context", []checkRun{run("a", "completed", "failure")}, []commitStatus{st("ctx", "success", "")}, "failure", nil},
		{"failure asking for a label needs the label", []checkRun{run("build", "completed", "success")},
			[]commitStatus{st("Schema Diff", "failure", schemaAsk)}, "needs-label", []string{"", "schema-approved"}},
		{"its same-named failed job waits on the label too", []checkRun{run("Docs check", "completed", "failure")},
			[]commitStatus{st("Docs Check", "failure", docsAsk)}, "needs-label", []string{"docs-approved", "docs-approved"}},
		{"a real failure still beats a label wait", []checkRun{run("test", "completed", "failure")},
			[]commitStatus{st("Schema Diff", "failure", schemaAsk)}, "failure", nil},
		{"a running job outranks a label wait", []checkRun{run("test", "in_progress", "")},
			[]commitStatus{st("Schema Diff", "failure", schemaAsk)}, "pending", nil},
		{"a failure the label won't unblock is red", nil,
			[]commitStatus{st("Schema Diff", "failure", "Forbidden vendor term in spec — see PR comment.")}, "failure", []string{""}},
		{"a passing status never needs a label", nil,
			[]commitStatus{st("Schema Diff", "success", "Changes acknowledged via schema-approved label.")}, "success", []string{""}},
	}
	for _, c := range cases {
		checks := ciChecks(c.runs, c.statuses)
		if got := aggregateCIState(checks); got != c.want {
			t.Errorf("%s: aggregateCIState() = %q, want %q", c.name, got, c.want)
		}
		if c.labels == nil {
			continue
		}
		got := make([]string, len(checks))
		for i, ch := range checks {
			got[i] = ch.NeedsLabel
		}
		if !slices.Equal(got, c.labels) {
			t.Errorf("%s: NeedsLabel = %q, want %q", c.name, got, c.labels)
		}
	}
}

func TestCIRollupKeepsOnlyTheNewestRunOfAJob(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			_, _ = w.Write([]byte(`{"check_runs":[
				{"id":9,"name":"Code owners","status":"completed","conclusion":"success"},
				{"id":4,"name":"Code owners","status":"completed","conclusion":"failure"},
				{"id":5,"name":"lint","status":"completed","conclusion":"skipped"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"statuses":[]}`))
	}))
	defer srv.Close()

	state, checks, err := New("t0ken", srv.URL, srv.Client()).CIRollup(t.Context(), "example-org/ab", "abc")
	if err != nil || state != "success" || len(checks) != 2 || checks[0].Conclusion != "success" {
		t.Fatalf("CIRollup = %q %+v, %v", state, checks, err)
	}
}

func TestCIRollupCancelledJob(t *testing.T) {
	cases := []struct {
		name, run, newest string // run: GET actions/runs/7 body; newest: the workflow's newest run on the branch
		want              string
	}{
		{"timed out with nothing newer is red", `{"id":7,"workflow_id":3,"status":"completed"}`, `{"workflow_runs":[{"id":7}]}`, "failure"},
		{"superseded by a newer run stays neutral", `{"id":7,"workflow_id":3,"status":"completed"}`, `{"workflow_runs":[{"id":8}]}`, "success"},
		{"a re-run in flight stays neutral", `{"id":7,"workflow_id":3,"status":"queued"}`, `{"workflow_runs":[{"id":7}]}`, "success"},
		{"a failed lookup stays neutral", ``, `{"workflow_runs":[]}`, "success"},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/check-runs"):
				_, _ = w.Write([]byte(`{"check_runs":[
					{"id":1,"name":"lint","status":"completed","conclusion":"success"},
					{"id":2,"name":"Build & Test","status":"completed","conclusion":"cancelled",
					 "html_url":"https://github.com/o/r/actions/runs/7/job/2"}]}`))
			case strings.HasSuffix(r.URL.Path, "/actions/runs/7") && c.run != "":
				_, _ = w.Write([]byte(c.run))
			case strings.HasSuffix(r.URL.Path, "/actions/workflows/3/runs"):
				_, _ = w.Write([]byte(c.newest))
			case strings.HasSuffix(r.URL.Path, "/status"):
				_, _ = w.Write([]byte(`{"statuses":[]}`))
			default:
				http.Error(w, "boom", http.StatusInternalServerError)
			}
		}))
		state, _, err := New("t0ken", srv.URL, srv.Client()).CIRollup(t.Context(), "o/r", "abc")
		srv.Close()
		if err != nil || state != c.want {
			t.Errorf("%s: CIRollup = %q, %v; want %q", c.name, state, err, c.want)
		}
	}
}
