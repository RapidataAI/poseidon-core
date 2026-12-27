package authz

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type fakePeople struct {
	people map[string]Subject
	err    error
	asked  []string
}

func (f *fakePeople) SubjectByID(_ context.Context, userID string) (Subject, error) {
	f.asked = append(f.asked, userID)
	return f.people[userID], f.err
}

const (
	capExport = moduleapi.Capability("notes.export")
	capAudit  = moduleapi.Capability("notes.audit")
	capRead   = moduleapi.Capability("notes.read")
)

func moduleCaps(t *testing.T) *Capabilities {
	t.Helper()
	cs := &Capabilities{}
	err := cs.Register("notes", []moduleapi.CapabilityRule{
		{Capability: capExport, MinRole: moduleapi.RoleMember},
		{Capability: capAudit, MinRole: moduleapi.RoleAdmin},
		{Capability: capRead, Allow: func(r moduleapi.Roles) bool { return r.Has(moduleapi.RoleViewer) }},
	})
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

// builtinPolicy binds group viewers, members and admins to the built-in role of that name and lists
// helm@example.com in gateway.authz.admins.
func builtinPolicy() *PolicyHolder {
	h := &PolicyHolder{}
	h.Store(Compile(nil, []string{" Helm@Example.com"}, nil, []v1alpha1.PoseidonRoleBinding{
		binding("viewers", RoleViewer, group("viewers")),
		binding("members", RoleMember, group("members")),
		binding("admins", RoleAdmin, group("admins")),
	}))
	return h
}

// Can over the member-and-up core capabilities, the admin-only one and three module ones: a role comes only
// from a binding or gateway.authz.admins, and a failed lookup is refused.
func TestServiceCan(t *testing.T) {
	core := []moduleapi.Capability{
		moduleapi.CapSpawnVessel, moduleapi.CapLaunchWork, moduleapi.CapAssign,
		moduleapi.CapApproveRun,
	}
	type want struct {
		core, export, audit, read bool
		access                    bool
		highest                   moduleapi.Role
	}
	synced := time.Now()
	in := func(groups ...string) Subject {
		return Subject{Email: "p@example.com", Groups: groups, GroupsAt: synced}
	}
	cases := []struct {
		name         string
		person       Subject
		err          error
		userID       string
		authDisabled bool
		want         want
	}{
		{"no binding holds nothing", Subject{Email: "p@example.com"}, nil, "u-1", false, want{highest: NoRole}},
		{"a group nothing binds holds nothing", in("sales"), nil, "u-1", false, want{highest: NoRole}},
		{"viewer group", in("viewers"), nil, "u-1", false, want{false, false, false, true, true, moduleapi.RoleViewer}},
		{"member lifts viewer", in("viewers", "members"), nil, "u-1", false, want{true, true, false, true, true, moduleapi.RoleMember}},
		{"admin group", in("admins"), nil, "u-1", false, want{true, true, true, true, true, moduleapi.RoleAdmin}},
		{"listed in Helm, no binding", Subject{Email: "helm@example.com"}, nil, "u-1", false, want{true, true, true, true, true, moduleapi.RoleAdmin}},
		{"lookup error fails closed", Subject{Email: "helm@example.com"}, errors.New("down"), "u-1", false, want{highest: NoRole}},
		{"no user id holds nothing", Subject{}, nil, " ", false, want{highest: NoRole}},
		{"no user id with auth disabled is admin", Subject{}, nil, " ", true, want{true, true, true, true, true, moduleapi.RoleAdmin}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			people := &fakePeople{people: map[string]Subject{"u-1": tc.person}, err: tc.err}
			s := Service{Subjects: people, Capabilities: moduleCaps(t), Bindings: builtinPolicy(), AuthDisabled: tc.authDisabled}
			ctx := context.Background()
			for _, c := range core {
				if got := s.Can(ctx, tc.userID, c); got != tc.want.core {
					t.Errorf("Can(%s) = %v, want %v", c, got, tc.want.core)
				}
			}
			highest, _ := s.HighestRole(ctx, tc.userID)
			got := want{core: tc.want.core, export: s.Can(ctx, tc.userID, capExport),
				audit: s.Can(ctx, tc.userID, capAudit), read: s.Can(ctx, tc.userID, capRead),
				access: s.HasAccess(ctx, tc.userID), highest: highest}
			if got != tc.want {
				t.Errorf("module capabilities = %+v, want %+v", got, tc.want)
			}
			if shared := s.Can(ctx, tc.userID, moduleapi.CapManageSharedCredentials); shared != tc.want.audit {
				t.Errorf("Can(%s) = %v, want %v (admin only)", moduleapi.CapManageSharedCredentials, shared, tc.want.audit)
			}
		})
	}
}

func TestServiceCanNormalizesAndRefusesUnknown(t *testing.T) {
	people := &fakePeople{people: map[string]Subject{"u-1": {Email: "helm@example.com"}}}
	s := Service{Subjects: people, Bindings: builtinPolicy()}
	for _, c := range []moduleapi.Capability{"teleport", capExport} {
		if s.Can(context.Background(), "u-1", c) {
			t.Errorf("%s: an unregistered capability must be refused, even for an admin", c)
		}
	}
	people.asked = nil
	s.Can(context.Background(), " u-1 ", moduleapi.CapAssign)
	if len(people.asked) != 1 || people.asked[0] != "u-1" {
		t.Errorf("looked up %q, want one trimmed lookup", people.asked)
	}
}

// One request reads a person once; a failed read is read again, never remembered.
func TestServiceRoleMemo(t *testing.T) {
	for name, err := range map[string]error{"read": nil, "failed read": errors.New("down")} {
		people := &fakePeople{people: map[string]Subject{"u-1": {Email: "helm@example.com"}}, err: err}
		s := Service{Subjects: people, Bindings: builtinPolicy()}
		memo := WithRoleMemo(context.Background())
		for range 2 {
			if got := s.Can(memo, "u-1", moduleapi.CapManageSharedCredentials); got != (err == nil) {
				t.Errorf("%s: Can = %v", name, got)
			}
		}
		if asked, want := len(people.asked), map[bool]int{true: 1, false: 2}[err == nil]; asked != want {
			t.Errorf("%s: read the person %d times, want %d", name, asked, want)
		}
	}
}

func TestCapabilitiesRegisterRefusesCollisions(t *testing.T) {
	cs := moduleCaps(t)
	for name, tc := range map[string]struct {
		module string
		rule   moduleapi.CapabilityRule
	}{
		"core capability":    {"notes", moduleapi.CapabilityRule{Capability: moduleapi.CapSpawnVessel, MinRole: moduleapi.RoleAdmin}},
		"already registered": {"notes", moduleapi.CapabilityRule{Capability: capExport, MinRole: moduleapi.RoleAdmin}},
		"no rule":            {"notes", moduleapi.CapabilityRule{Capability: "notes.wipe"}},
	} {
		if err := cs.Register(tc.module, []moduleapi.CapabilityRule{tc.rule}); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
	viewer := &fakePeople{people: map[string]Subject{"u-1": {Email: "p@example.com", Groups: []string{"viewers"}, GroupsAt: time.Now()}}}
	if (Service{Subjects: viewer, Capabilities: cs, Bindings: builtinPolicy()}).Can(context.Background(), "u-1", capExport) {
		t.Error("a refused registration replaced the module's own rule")
	}
	const capCustom moduleapi.Capability = "notes.custom"
	if err := cs.Register("notes", []moduleapi.CapabilityRule{{
		Capability: capCustom,
		Allow:      func(r moduleapi.Roles) bool { return !r.Has(moduleapi.RoleViewer) },
	}}); err != nil {
		t.Fatal(err)
	}
	if (Service{Subjects: &fakePeople{}, Capabilities: cs, Bindings: builtinPolicy()}).Can(context.Background(), "", capCustom) {
		t.Error("empty user id passed a custom negative Allow predicate")
	}
	const capOther moduleapi.Capability = "other.read"
	if err := cs.Register("other", []moduleapi.CapabilityRule{{Capability: capOther, MinRole: moduleapi.RoleMember}}); err != nil {
		t.Fatal(err)
	}
	member := &fakePeople{people: map[string]Subject{"u-1": {Email: "p@example.com", Groups: []string{"members"}, GroupsAt: time.Now()}}}
	svc := Service{Subjects: member, Capabilities: cs, Bindings: builtinPolicy()}
	svc.Withdraw("notes")
	if svc.Can(context.Background(), "u-1", capCustom) || svc.Can(context.Background(), "u-1", capExport) {
		t.Error("withdrawn module capability still allowed")
	}
	if !svc.Can(context.Background(), "u-1", capOther) {
		t.Error("withdrawing notes dropped another module's capability")
	}
	cs.Seal()
	if err := cs.Register("late", []moduleapi.CapabilityRule{{Capability: "late.read", MinRole: moduleapi.RoleMember}}); err == nil {
		t.Error("Register succeeded after Seal")
	}
	// Withdraw must still revoke a module that fails at Mount after Seal.
	svc.Withdraw("other")
	if svc.Can(context.Background(), "u-1", capOther) {
		t.Error("Withdraw after Seal failed to revoke other's capability")
	}
}

// Explain says where each of a person's admin grants comes from.
func TestExplainAdminSources(t *testing.T) {
	synced := time.Now()
	for _, tc := range []struct {
		name   string
		person Subject
		want   string
	}{
		{"nobody's admin", Subject{Email: "p@example.com", Groups: []string{"viewers"}, GroupsAt: synced}, ""},
		{"no binding", Subject{Email: "p@example.com"}, ""},
		{"in Helm", Subject{Email: "helm@example.com"}, "helm"},
		{"in Helm and a group binding", Subject{Email: "helm@example.com", Groups: []string{"admins"}, GroupsAt: synced}, "helm,binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grants, err := Service{Bindings: builtinPolicy()}.Explain(tc.person)
			var got []string
			for _, g := range grants {
				if g.Role == RoleAdmin {
					got = append(got, g.Source)
				}
			}
			if err != nil || strings.Join(got, ",") != tc.want {
				t.Errorf("admin sources = %v, %v; want %q", got, err, tc.want)
			}
		})
	}
}
