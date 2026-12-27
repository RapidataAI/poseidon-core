package webhook

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

// panicSeer fails the test if a workflow event reaches delivery dedup.
type panicSeer struct{ t *testing.T }

func (s panicSeer) Seen(string) bool {
	s.t.Error("a workflow event reached the delivery dedup, which reads Postgres")
	return false
}

func TestWorkflowEventsReachTheBusWithTheirStep(t *testing.T) {
	bus := vcsbus.New()
	var runs []moduleapi.PipelineRunEvent
	var jobs []moduleapi.PipelineJobEvent
	bus.OnPipelineRun(func(_ context.Context, ev moduleapi.PipelineRunEvent) error {
		runs = append(runs, ev)
		return nil
	})
	bus.OnPipelineJob(func(_ context.Context, ev moduleapi.PipelineJobEvent) error {
		jobs = append(jobs, ev)
		return nil
	})
	h := NewHandler(testSecret, "", nil, nil)
	h.Pipelines = bus
	h.Seen = panicSeer{t}

	run := `{"action":"requested","workflow_run":{"id":9,"path":".github/workflows/build.yml",
		"display_title":"build bld_1","status":"queued","html_url":"https://gh/runs/9"},
		"repository":{"full_name":"o/r"}}`
	wantRun := moduleapi.PipelineRunEvent{
		Provider: "github", Repo: "o/r", PipelinePath: ".github/workflows/build.yml",
		DisplayTitle: "build bld_1", Status: "queued", URL: "https://gh/runs/9",
		RunID: "9", RunNumericID: 9,
	}
	if w := post(t, h, "workflow_run", run, sign([]byte(run))); w.Code != 204 || len(runs) != 1 || runs[0] != wantRun {
		t.Fatalf("workflow_run: %d %+v", w.Code, runs)
	}

	for _, tc := range []struct{ name, steps, status, conclusion, want string }{
		{"queued", `[]`, "queued", "", ""},
		{"running", `[{"name":"Set up job","status":"completed","conclusion":"success"},
			{"name":"Build & push","status":"in_progress"},{"name":"Post","status":"queued"}]`, "in_progress", "", "Build & push"},
		{"failed", `[{"name":"Set up job","status":"completed","conclusion":"success"},
			{"name":"Build & push","status":"completed","conclusion":"failure"},
			{"name":"Post","status":"completed","conclusion":"skipped"}]`, "completed", "failure", "Build & push"},
		{"succeeded", `[{"name":"Build","status":"completed","conclusion":"success"},
			{"name":"Post","status":"completed","conclusion":"success"}]`, "completed", "success", "Post"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jobs = nil
			body := `{"action":"x","workflow_job":{"id":7,"run_id":9,"name":"docker","status":"` + tc.status +
				`","conclusion":"` + tc.conclusion + `","html_url":"https://gh/job/7","steps":` + tc.steps +
				`},"repository":{"full_name":"o/r"}}`
			w := post(t, h, "workflow_job", body, sign([]byte(body)))
			if w.Code != 204 || len(jobs) != 1 || jobs[0].Provider != "github" || jobs[0].CurrentStep != tc.want ||
				jobs[0].RunID != "9" || jobs[0].RunNumericID != 9 ||
				jobs[0].JobID != "7" || jobs[0].JobNumericID != 7 || jobs[0].Conclusion != tc.conclusion {
				t.Fatalf("workflow_job: %d %+v", w.Code, jobs)
			}
		})
	}
}
