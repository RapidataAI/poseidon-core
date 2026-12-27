package runs

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The approval prompt says what to do next: wait, trigger, or read the status first when the start's
// outcome is unknown, never "nothing has run" for a run that may have.
func TestApprovalPrompt(t *testing.T) {
	run := &Run{ID: 7, Slug: "replay", ApproverID: "riley@example.com", ApproverEmail: "riley@example.com", MaxRuns: 1, RunsUsed: 1}
	for _, tc := range []struct {
		name               string
		started, uncertain bool
		want, never        string
	}{
		{"started", true, false, "already running", "Nothing has run yet"},
		{"not started", false, false, "1 already used", "unknown"},
		{"outcome unknown", false, true, "Read the run's status", "already used"},
	} {
		p := buildApprovalPrompt(run, tc.started, tc.uncertain)
		if !strings.Contains(p, tc.want) || strings.Contains(p, tc.never) {
			t.Errorf("%s: prompt = %q", tc.name, p)
		}
	}
}

type fakeRunAuthz struct {
	moduleapi.Authz
	admins map[string]bool
}

func (f fakeRunAuthz) Can(_ context.Context, id string, p moduleapi.Permission) bool {
	return p == PermDecideAny && f.admins[id]
}

type fakeRunAuthors struct {
	moduleapi.ChatAuthors
	shared bool
	err    error
}

func (fakeRunAuthors) ReachesOnly(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (f fakeRunAuthors) SharedBeyondOwner(context.Context, string, string) (bool, error) {
	return f.shared, f.err
}

func TestCanApproveOrStartSharedVessel(t *testing.T) {
	ctx := context.Background()
	run := &Run{ID: 1, VesselName: "ves-1", AuthorID: "owner-1", ApproverID: "admin-1", ApproverEmail: "admin@x"}
	authz := fakeRunAuthz{admins: map[string]bool{"admin-1": true}}
	for _, tc := range []struct {
		name    string
		shared  bool
		err     error
		userID  string
		wantErr int
	}{
		{"owner allowed on shared", true, nil, "owner-1", 0},
		{"admin allowed on private", false, nil, "admin-1", 0},
		{"admin refused on shared", true, nil, "admin-1", http.StatusForbidden},
		{"non-admin refused", false, nil, "other-1", http.StatusForbidden},
		{"shared lookup error fails closed 503", false, errors.New("db"), "admin-1", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Decider{policy: authz, Authors: fakeRunAuthors{shared: tc.shared, err: tc.err}}
			herr := d.CanApproveOrStart(ctx, run, tc.userID)
			if tc.wantErr == 0 && herr != nil {
				t.Fatalf("unexpected err: %v", herr)
			}
			if tc.wantErr != 0 && (herr == nil || herr.Status != tc.wantErr) {
				t.Fatalf("err = %v, want status %d", herr, tc.wantErr)
			}
		})
	}
	// Nil Authors fails closed (503) for admins while still permitting the run's owner.
	nilAuthors := &Decider{policy: authz}
	if herr := nilAuthors.CanApproveOrStart(ctx, run, "admin-1"); herr == nil || herr.Status != http.StatusServiceUnavailable {
		t.Fatalf("admin with nil Authors = %v, want 503", herr)
	}
	if herr := nilAuthors.CanApproveOrStart(ctx, run, "owner-1"); herr != nil {
		t.Fatalf("owner with nil Authors = %v, want nil", herr)
	}
	// An admin-approved grant lapses if the vessel later becomes shared.
	d := &Decider{policy: authz, Authors: fakeRunAuthors{shared: true}}
	if herr := d.RequireApprovedByAuthorOrAdmin(ctx, run); herr == nil || herr.Status != http.StatusForbidden {
		t.Fatalf("RequireApprovedByAuthorOrAdmin on shared = %v, want 403", herr)
	}
}

type grantedOn struct {
	moduleapi.Authz
	resources []string
}

func (g grantedOn) CanOn(_ context.Context, _ string, p moduleapi.Permission, r string) bool {
	return p == PermUse && slices.Contains(g.resources, r)
}

// A run's author needs write-runs.use on every capability it asks for, a scoped one by its name.
func TestRefuseUngranted(t *testing.T) {
	d := NewDecider(nil, nil, nil, grantedOn{resources: []string{"mongo-write", "gcs-write"}})
	for caps, want := range map[string]bool{
		"mongo-write":               true,
		"mongo-write,gcs-write->b1": true,
		"mongo-write,kayzen-write":  false,
	} {
		herr := d.RefuseUngranted(context.Background(), "u-1", strings.Split(caps, ","))
		if (herr == nil) != want || herr != nil && herr.Status != http.StatusForbidden {
			t.Errorf("%s: refused = %v, want allowed %v", caps, herr, want)
		}
	}
}
