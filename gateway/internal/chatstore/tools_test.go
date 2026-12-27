package chatstore

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/tooluse"
)

// A tool that reads a binary file returns NUL bytes, which jsonb rejects as \u0000; none may reach
// the insert, and the caller's step is left as it was.
func TestWithoutNUL(t *testing.T) {
	detail := &tooluse.Detail{Input: "file_path: a.bin", Output: "PK\x03\x04\x00\x00", Diff: []string{"+a\x00b"}}
	step := tooluse.Step{
		Verb: "Read", Target: "a\x00.bin", Result: "1\x00 line",
		Plan:   []tooluse.PlanItem{{Text: "x\x00", Status: "pending"}},
		Detail: detail,
	}

	got := withoutNUL(step)

	b, err := json.Marshal(struct {
		S tooluse.Step
		D *tooluse.Detail
	}{got, got.Detail})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `\u0000`) {
		t.Fatalf("NUL survived: %s", b)
	}
	if got.Target != "a.bin" || got.Detail.Output != "PK\x03\x04" || got.Detail.Diff[0] != "+ab" || got.Plan[0].Status != "pending" {
		t.Fatalf("got %+v / %+v", got, got.Detail)
	}
	if detail.Output != "PK\x03\x04\x00\x00" || step.Plan[0].Text != "x\x00" {
		t.Fatal("withoutNUL mutated the caller's step")
	}
}
