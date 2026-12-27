package runs

import (
	"context"
	"net/http"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// TestApprovalFollowsTheRunApprovalPolicyIntegration: approving asks core's policy for
// CapApproveRun (it denies only a bare viewer person) and takes the run's author, whose
// credentials it runs with, so a refused approver changes nothing.
func TestApprovalFollowsTheRunApprovalPolicyIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	policy := moduletest.Authz{Deny: map[string][]moduleapi.Capability{
		"viewer@example.com": {moduleapi.CapApproveRun},
		"riley@example.com":  {moduleapi.CapSpawnVessel, moduleapi.CapAssign},
	}, AdminOnly: []moduleapi.Permission{PermDecideAny}}
	d := NewDecider(store, NewRegistry(func(string) string { return "" }), nil, policy)

	run, _ := store.Propose(ctx, testProposal("session-rbac", "noop"))
	for approver, code := range map[string]string{"viewer@example.com": "forbidden", "teammate@example.com": "not_author"} {
		if _, derr := d.Approve(ctx, run.ID, ApproveRequest{Approver: moduleapi.Person{ID: approver, Email: approver}}); derr == nil ||
			derr.Status != http.StatusForbidden || derr.Code != code {
			t.Fatalf("approver %s = %+v, want 403 %s", approver, derr, code)
		}
	}
	if got, _ := store.Get(ctx, run.ID); got.Status != runspec.StatusProposed {
		t.Fatalf("a refused approval left the run %s", got.Status)
	}
	approved, derr := d.Approve(ctx, run.ID, ApproveRequest{Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}})
	if derr != nil || approved.Status != runspec.StatusApproved || approved.ApproverEmail != "riley@example.com" {
		t.Fatalf("the author approving = %+v, %+v", approved, derr)
	}
	policy.Deny["riley@example.com"] = append(policy.Deny["riley@example.com"], moduleapi.CapApproveRun)
	if derr := d.RequireApprovedByAuthorOrAdmin(ctx, approved); derr == nil || derr.Code != "not_author_approved" {
		t.Fatalf("a grant whose approver lost core.approve-run = %+v, want 403 not_author_approved", derr)
	}
}
