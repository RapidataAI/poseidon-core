package authz

import (
	"context"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const permUse = moduleapi.Permission("write-runs.use")

type fakeSubjects map[string]Subject

func (f fakeSubjects) SubjectByID(_ context.Context, id string) (Subject, error) {
	return f[id], nil
}

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	runs := moduleapi.Manifest{ID: "write-runs", Title: "Write runs", Permissions: []moduleapi.PermissionRule{
		{Permission: permUse, Title: "Use", DefaultRole: moduleapi.RoleMember, Scoped: true}}}
	db := moduleapi.Manifest{ID: "dbexplorer", Title: "Databases", Permissions: []moduleapi.PermissionRule{
		{Permission: "dbexplorer.write", Title: "Write", DefaultRole: moduleapi.RoleAdmin}}}
	c, err := BuildCatalog(CorePermissions, []moduleapi.Manifest{runs, db})
	if err != nil {
		t.Fatal(err)
	}
	if problems := c.Restrict(Restricted{permUse: {"mongo-write", "kayzen-write"}}); len(problems) > 0 {
		t.Fatal(problems)
	}
	return c
}

func role(name string, rules ...v1alpha1.RoleRule) v1alpha1.PoseidonRole {
	return v1alpha1.PoseidonRole{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.PoseidonRoleSpec{Rules: rules}}
}

func binding(name, roleRef string, subjects ...v1alpha1.Subject) v1alpha1.PoseidonRoleBinding {
	return v1alpha1.PoseidonRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.PoseidonRoleBindingSpec{RoleRef: roleRef, Subjects: subjects}}
}

func group(n string) v1alpha1.Subject { return v1alpha1.Subject{Kind: v1alpha1.SubjectGroup, Name: n} }
func user(n string) v1alpha1.Subject  { return v1alpha1.Subject{Kind: v1alpha1.SubjectUser, Name: n} }

// What a person may do once roles and bindings compile: a group bound to data-ops reaches the restricted
// mongo-write and not kayzen-write; built-in member reaches neither; an invalid role grants nothing.
func TestPolicyDecides(t *testing.T) {
	c := testCatalog(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	roles := []v1alpha1.PoseidonRole{
		role("data-ops", v1alpha1.RoleRule{Permissions: []string{"write-runs.use"}, Resources: []string{"mongo-write"}},
			v1alpha1.RoleRule{Permissions: []string{"dbexplorer.*"}}),
		role("broken", v1alpha1.RoleRule{Permissions: []string{"write-runs.use", "nope.x"}}),
	}
	bindings := []v1alpha1.PoseidonRoleBinding{
		binding("data-ops", "data-ops", group("data-ops")),
		binding("users", "member", group("poseidon-users")),
		binding("karl", "data-ops", user("karl@example.com")),
		binding("broken", "broken", group("everyone")),
		binding("admins", "admin", user("boss@example.com")),
	}
	holder := &PolicyHolder{}
	holder.Store(Compile(c, []string{"helm@example.com"}, roles, bindings))
	fresh := now.Add(-time.Minute)
	people := fakeSubjects{
		"ops":    {Email: "o@example.com", Groups: []string{"data-ops", "poseidon-users"}, GroupsAt: fresh},
		"member": {Email: "m@example.com", Groups: []string{"poseidon-users"}, GroupsAt: fresh},
		"karl":   {Email: "karl@example.com"},
		"stale":  {Email: "s@example.com", Groups: []string{"data-ops"}, GroupsAt: now.Add(-8 * 24 * time.Hour)},
		"broken": {Email: "b@example.com", Groups: []string{"everyone"}, GroupsAt: fresh},
		"none":   {Email: "n@example.com"},
		"helm":   {Email: "helm@example.com"},
		"boss":   {Email: "boss@example.com"},
	}
	svc := Service{Subjects: people, Bindings: holder, GroupsMaxAge: 7 * 24 * time.Hour,
		Now: func() time.Time { return now }, Capabilities: &Capabilities{}}
	if err := svc.Register("write-runs", []moduleapi.CapabilityRule{{Capability: permUse, MinRole: moduleapi.RoleMember}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Register("dbexplorer", []moduleapi.CapabilityRule{{Capability: "dbexplorer.write", MinRole: moduleapi.RoleAdmin}}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		person, resource string
		perm             moduleapi.Permission
		want             bool
	}{
		{"ops", "mongo-write", permUse, true},
		{"ops", "kayzen-write", permUse, false},
		{"ops", "gcs-write", permUse, true},
		{"ops", "", "dbexplorer.write", true},
		{"ops", "", moduleapi.CapSpawnVessel, true},
		{"member", "mongo-write", permUse, false},
		{"member", "gcs-write", permUse, true},
		{"member", "", permUse, true},
		{"member", "", "dbexplorer.write", false},
		{"karl", "mongo-write", permUse, true},
		{"karl", "gcs-write", permUse, false},
		{"karl", "", moduleapi.CapSpawnVessel, false},
		{"stale", "mongo-write", permUse, false},
		{"broken", "gcs-write", permUse, false},
		{"none", "gcs-write", permUse, false},
		{"helm", "kayzen-write", permUse, true},
		{"boss", "kayzen-write", permUse, true},
	} {
		if got := svc.CanOn(ctx, tc.person, tc.perm, tc.resource); got != tc.want {
			t.Errorf("%s CanOn(%s, %q) = %v, want %v", tc.person, tc.perm, tc.resource, got, tc.want)
		}
	}
	for person, want := range map[string]struct {
		names []string
		all   bool
	}{"ops": {[]string{"mongo-write"}, false}, "karl": {[]string{"mongo-write"}, false}, "helm": {nil, true}} {
		names, all := svc.Resources(ctx, person, permUse)
		if !reflect.DeepEqual(names, want.names) || all != want.all {
			t.Errorf("%s Resources = %v, %v; want %v, %v", person, names, all, want.names, want.all)
		}
	}
	if !svc.HasAccess(ctx, "karl") || svc.HasAccess(ctx, "none") {
		t.Error("a custom role alone must open the dashboard, and no role must not")
	}
	unloaded := svc
	unloaded.Bindings = &PolicyHolder{}
	if unloaded.CanOn(ctx, "helm", permUse, "gcs-write") {
		t.Error("a check before the first policy loaded passed")
	}
}

// One row per deny code: a role or binding with any of them grants nothing.
func TestValidateRoleAndBinding(t *testing.T) {
	c := testCatalog(t)
	exists := func(n string) bool { return n == "data-ops" }
	for name, tc := range map[string]struct {
		role    *v1alpha1.PoseidonRole
		binding *v1alpha1.PoseidonRoleBinding
		code    string
	}{
		"unknown permission":       {role: ptr(role("x", v1alpha1.RoleRule{Permissions: []string{"nope.x"}})), code: CodeUnknownPermission},
		"wildcard matching none":   {role: ptr(role("x", v1alpha1.RoleRule{Permissions: []string{"nope.*"}})), code: CodeUnknownPermission},
		"resources on unscoped":    {role: ptr(role("x", v1alpha1.RoleRule{Permissions: []string{"dbexplorer.write"}, Resources: []string{"a"}})), code: CodeNotResourceScoped},
		"built-in name":            {role: ptr(role("member", v1alpha1.RoleRule{Permissions: []string{"write-runs.use"}})), code: CodeReservedName},
		"missing role":             {binding: ptr(binding("b", "ghost", group("g"))), code: CodeRoleNotFound},
		"user that is no email":    {binding: ptr(binding("b", "data-ops", user("Karl"))), code: CodeBadSubject},
		"unknown subject kind":     {binding: ptr(binding("b", "data-ops", v1alpha1.Subject{Kind: "Team", Name: "x"})), code: CodeBadSubject},
		"valid role":               {role: ptr(role("x", v1alpha1.RoleRule{Permissions: []string{"write-runs.*"}, Resources: []string{"a"}}))},
		"valid binding to builtin": {binding: ptr(binding("b", "admin", group("g"), user("a@example.com")))},
	} {
		var problems []Problem
		if tc.role != nil {
			problems = c.ValidateRole(tc.role)
		} else {
			problems = c.ValidateBinding(tc.binding, exists)
		}
		if got := firstCode(problems); got != tc.code {
			t.Errorf("%s: code = %q, want %q (%v)", name, got, tc.code, problems)
		}
	}
}

func firstCode(ps []Problem) string {
	if len(ps) == 0 {
		return ""
	}
	return ps[0].Code
}

func ptr[T any](v T) *T { return &v }
