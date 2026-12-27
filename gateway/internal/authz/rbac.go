package authz

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The deny codes a role or binding is refused with.
const (
	CodeUnknownPermission = "unknown_permission"
	CodeNotResourceScoped = "not_resource_scoped"
	CodeRoleNotFound      = "role_not_found"
	CodeReservedName      = "reserved_name"
	CodeBadSubject        = "bad_subject"
)

// Problem is one reason a role or binding grants nothing.
type Problem struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (p Problem) String() string { return p.Code + ": " + p.Field + ": " + p.Message }

// BuiltinRole reports whether name is one of the reserved roles the catalog defines: admin, member, viewer.
func BuiltinRole(name string) bool { return moduleapi.Role(name).Valid() }

// Restricted maps a scoped permission to the resources built-in member and viewer do not cover.
type Restricted map[moduleapi.Permission][]string

// ParseRestricted reads POSEIDON_AUTHZ_RESTRICTED, a JSON object of permission to resource names; empty is none.
func ParseRestricted(s string) (Restricted, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var r Restricted
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		return nil, fmt.Errorf("restricted must be a JSON object of permission to resource names: %w", err)
	}
	return r, nil
}

// Restrict sets which resources built-in member and viewer do not cover. It returns one problem per
// entry naming a permission the catalog lacks or one not checked on a resource; those entries are dropped.
func (c *Catalog) Restrict(r Restricted) []Problem {
	var problems []Problem
	c.restricted = Restricted{}
	for p, names := range r {
		e, ok := c.byName[p]
		switch {
		case !ok:
			problems = append(problems, Problem{CodeUnknownPermission, string(p), "no enabled module declares it"})
		case !e.Scoped:
			problems = append(problems, Problem{CodeNotResourceScoped, string(p), "it is not checked on a resource"})
		default:
			c.restricted[p] = slices.Clone(names)
		}
	}
	return problems
}

// RestrictedOn reports whether resource is one gateway.authz.restricted keeps from built-in member and viewer.
func (c *Catalog) RestrictedOn(p moduleapi.Permission, resource string) bool {
	return c != nil && resource != "" && slices.Contains(c.restricted[p], resource)
}

// expand resolves one rule entry to catalog permissions: a name, or "<prefix>.*" for every name under it.
func (c *Catalog) expand(entry string) []moduleapi.Permission {
	if prefix, ok := strings.CutSuffix(entry, "*"); ok {
		var out []moduleapi.Permission
		for _, e := range c.ordered {
			if prefix != "" && strings.HasSuffix(prefix, ".") && strings.HasPrefix(string(e.Permission), prefix) {
				out = append(out, e.Permission)
			}
		}
		return out
	}
	if _, ok := c.byName[moduleapi.Permission(entry)]; ok {
		return []moduleapi.Permission{moduleapi.Permission(entry)}
	}
	return nil
}

// scopedOnly is the permissions in perms checked on a resource: a wildcard rule with resources covers only those.
func (c *Catalog) scopedOnly(perms []moduleapi.Permission) []moduleapi.Permission {
	var out []moduleapi.Permission
	for _, p := range perms {
		if c.byName[p].Scoped {
			out = append(out, p)
		}
	}
	return out
}

// ValidateRole lists why r would grant nothing; none means it is valid against the catalog.
func (c *Catalog) ValidateRole(r *v1alpha1.PoseidonRole) []Problem {
	var problems []Problem
	if BuiltinRole(r.Name) {
		problems = append(problems, Problem{CodeReservedName, "metadata.name", r.Name + " is a built-in role"})
	}
	for i, rule := range r.Spec.Rules {
		for j, entry := range rule.Permissions {
			field := fmt.Sprintf("spec.rules[%d].permissions[%d]", i, j)
			perms := c.expand(entry)
			if len(perms) == 0 {
				problems = append(problems, Problem{CodeUnknownPermission, field, entry + " names no permission of an enabled module"})
				continue
			}
			if len(rule.Resources) > 0 && len(c.scopedOnly(perms)) == 0 {
				problems = append(problems, Problem{CodeNotResourceScoped, field,
					entry + " is not checked on a resource, so the rule's resources cannot narrow it"})
			}
		}
	}
	return problems
}

// ValidateBinding lists why b would grant nothing; roleExists answers for roles that are not built in.
func (c *Catalog) ValidateBinding(b *v1alpha1.PoseidonRoleBinding, roleExists func(string) bool) []Problem {
	var problems []Problem
	if !BuiltinRole(b.Spec.RoleRef) && (roleExists == nil || !roleExists(b.Spec.RoleRef)) {
		problems = append(problems, Problem{CodeRoleNotFound, "spec.roleRef", "no valid role " + b.Spec.RoleRef})
	}
	for i, s := range b.Spec.Subjects {
		field := fmt.Sprintf("spec.subjects[%d]", i)
		switch {
		case strings.TrimSpace(s.Name) == "":
			problems = append(problems, Problem{CodeBadSubject, field, "needs a name"})
		case s.Kind == v1alpha1.SubjectUser && moduleapi.NormalizeEmail(s.Name) != s.Name:
			problems = append(problems, Problem{CodeBadSubject, field, "a User is a lower-case email address"})
		case s.Kind != v1alpha1.SubjectUser && s.Kind != v1alpha1.SubjectGroup:
			problems = append(problems, Problem{CodeBadSubject, field, "kind must be User or Group"})
		}
	}
	return problems
}

type compiledRule struct {
	perms     map[moduleapi.Permission]bool
	resources []string
}

// RuleView is one rule as the Access page shows it.
type RuleView struct {
	Permissions []string `json:"permissions"`
	Resources   []string `json:"resources,omitempty"`
}

// RoleView is one role, built in or from git, with whether it grants anything.
type RoleView struct {
	Name    string     `json:"name"`
	Builtin bool       `json:"builtin"`
	Rules   []RuleView `json:"rules"`
	Ready   bool       `json:"ready"`
	Reason  string     `json:"reason"`

	generation int64
	problem    *Problem
}

// BindingView is one binding with whether it grants anything.
type BindingView struct {
	Name     string             `json:"name"`
	RoleRef  string             `json:"roleRef"`
	Subjects []v1alpha1.Subject `json:"subjects"`
	Ready    bool               `json:"ready"`
	Reason   string             `json:"reason"`

	generation int64
	problem    *Problem
}

// Policy is the compiled roles and bindings; it is never changed, only replaced.
type Policy struct {
	catalog  *Catalog
	roles    map[string][]compiledRule
	byUser   map[string][]string
	byGroup  map[string][]string
	views    []RoleView
	bindings []BindingView
	admins   []string
}

// Compile builds the policy from admins (gateway.authz.admins, held only in memory) and the custom resources:
// a role or binding with a problem grants nothing.
func Compile(c *Catalog, admins []string, roles []v1alpha1.PoseidonRole, bindings []v1alpha1.PoseidonRoleBinding) *Policy {
	p := &Policy{catalog: c, roles: map[string][]compiledRule{}, byUser: map[string][]string{}, byGroup: map[string][]string{}}
	for _, e := range admins {
		if e = moduleapi.NormalizeEmail(e); e != "" && !slices.Contains(p.admins, e) {
			p.admins = append(p.admins, e)
		}
	}
	for _, b := range []moduleapi.Role{moduleapi.RoleAdmin, moduleapi.RoleMember, moduleapi.RoleViewer} {
		p.views = append(p.views, RoleView{Name: string(b), Builtin: true, Rules: c.builtinRules(b), Ready: true, Reason: "Builtin"})
	}
	for i := range roles {
		r := &roles[i]
		view := RoleView{Name: r.Name, Rules: ruleViews(r.Spec.Rules), Ready: true, Reason: "Valid", generation: r.Generation}
		if problems := c.ValidateRole(r); len(problems) > 0 {
			view.Ready, view.Reason, view.problem = false, problems[0].String(), &problems[0]
		} else {
			p.roles[r.Name] = c.compileRules(r.Spec.Rules)
		}
		p.views = append(p.views, view)
	}
	exists := func(name string) bool { _, ok := p.roles[name]; return ok }
	for i := range bindings {
		b := &bindings[i]
		view := BindingView{Name: b.Name, RoleRef: b.Spec.RoleRef, Subjects: slices.Clone(b.Spec.Subjects), Ready: true,
			Reason: "Valid", generation: b.Generation}
		if problems := c.ValidateBinding(b, exists); len(problems) > 0 {
			view.Ready, view.Reason, view.problem = false, problems[0].String(), &problems[0]
		} else {
			for _, s := range b.Spec.Subjects {
				idx := p.byGroup
				if s.Kind == v1alpha1.SubjectUser {
					idx = p.byUser
				}
				if !slices.Contains(idx[s.Name], b.Spec.RoleRef) {
					idx[s.Name] = append(idx[s.Name], b.Spec.RoleRef)
				}
			}
		}
		p.bindings = append(p.bindings, view)
	}
	slices.SortStableFunc(p.views[3:], func(a, b RoleView) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(p.bindings, func(a, b BindingView) int { return strings.Compare(a.Name, b.Name) })
	return p
}

func ruleViews(rules []v1alpha1.RoleRule) []RuleView {
	out := make([]RuleView, 0, len(rules))
	for _, r := range rules {
		out = append(out, RuleView{Permissions: slices.Clone(r.Permissions), Resources: slices.Clone(r.Resources)})
	}
	return out
}

func (c *Catalog) compileRules(rules []v1alpha1.RoleRule) []compiledRule {
	out := make([]compiledRule, 0, len(rules))
	for _, r := range rules {
		cr := compiledRule{perms: map[moduleapi.Permission]bool{}, resources: slices.Clone(r.Resources)}
		for _, entry := range r.Permissions {
			perms := c.expand(entry)
			if len(r.Resources) > 0 {
				perms = c.scopedOnly(perms)
			}
			for _, p := range perms {
				cr.perms[p] = true
			}
		}
		out = append(out, cr)
	}
	return out
}

// builtinRules is what a built-in role holds, as rules: admin everything, member and viewer every permission
// whose default role they reach, each restricted permission on every resource but its restricted ones.
func (c *Catalog) builtinRules(r moduleapi.Role) []RuleView {
	if r == moduleapi.RoleAdmin {
		return []RuleView{{Permissions: []string{"*"}}}
	}
	var plain []string
	var out []RuleView
	for _, e := range c.Entries() {
		if !(moduleapi.Roles{r}).AtLeast(e.DefaultRole) {
			continue
		}
		if names := c.restricted[e.Permission]; len(names) > 0 {
			out = append(out, RuleView{Permissions: []string{string(e.Permission)}, Resources: []string{"all but " + strings.Join(names, ", ")}})
			continue
		}
		plain = append(plain, string(e.Permission))
	}
	if len(plain) > 0 {
		out = append([]RuleView{{Permissions: plain}}, out...)
	}
	return out
}

// HelmAdmin reports whether gateway.authz.admins lists email.
func (p *Policy) HelmAdmin(email string) bool {
	email = moduleapi.NormalizeEmail(email)
	return p != nil && email != "" && slices.Contains(p.admins, email)
}

// RolesOf is the roles bindings give a person by email and by any of groups, sorted.
func (p *Policy) RolesOf(email string, groups []string) []string {
	if p == nil {
		return nil
	}
	var out []string
	add := func(names []string) {
		for _, n := range names {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	add(p.byUser[moduleapi.NormalizeEmail(email)])
	for _, g := range groups {
		add(p.byGroup[g])
	}
	slices.Sort(out)
	return out
}

// Why is each binding role a person holds with what earned it ("group data-ops", "user").
func (p *Policy) Why(email string, groups []string) map[string][]string {
	out := map[string][]string{}
	if p == nil {
		return out
	}
	for _, r := range p.byUser[moduleapi.NormalizeEmail(email)] {
		out[r] = append(out[r], "user binding")
	}
	for _, g := range groups {
		for _, r := range p.byGroup[g] {
			out[r] = append(out[r], "group "+g)
		}
	}
	return out
}

// Allows reports whether any of roles holds perm, on resource when it is not "": admin always, member and
// viewer by the permission's default role outside its restricted resources, a custom role by its rules.
// With resource "", a rule naming any resource passes.
func (p *Policy) Allows(roles []string, perm moduleapi.Permission, resource string) bool {
	if p == nil {
		return false
	}
	e, known := p.catalog.Lookup(perm)
	for _, r := range roles {
		switch moduleapi.Role(r) {
		case moduleapi.RoleAdmin:
			return true
		case moduleapi.RoleMember, moduleapi.RoleViewer:
			if known && (moduleapi.Roles{moduleapi.Role(r)}).AtLeast(e.DefaultRole) && !p.catalog.RestrictedOn(perm, resource) {
				return true
			}
		default:
			if p.customAllows(r, perm, resource) {
				return true
			}
		}
	}
	return false
}

func (p *Policy) customAllows(role string, perm moduleapi.Permission, resource string) bool {
	for _, rule := range p.roles[role] {
		if rule.perms[perm] && (resource == "" || len(rule.resources) == 0 || slices.Contains(rule.resources, resource)) {
			return true
		}
	}
	return false
}

// resources is what custom roles grant on perm: the names their rules list, and all when a rule lists none.
func (p *Policy) resources(roles []string, perm moduleapi.Permission) (names []string, all bool) {
	if p == nil {
		return nil, false
	}
	for _, r := range roles {
		for _, rule := range p.roles[r] {
			if !rule.perms[perm] {
				continue
			}
			if len(rule.resources) == 0 {
				return nil, true
			}
			for _, n := range rule.resources {
				if !slices.Contains(names, n) {
					names = append(names, n)
				}
			}
		}
	}
	slices.Sort(names)
	return names, false
}

func (p *Policy) restrictedOn(perm moduleapi.Permission, resource string) bool {
	return p != nil && p.catalog.RestrictedOn(perm, resource)
}

func (p *Policy) anyRestricted(perm moduleapi.Permission) bool {
	return p != nil && p.catalog != nil && len(p.catalog.restricted[perm]) > 0
}

// Roles lists the built-in roles, then every role from git, with whether each is valid.
func (p *Policy) Roles() []RoleView {
	if p == nil {
		return []RoleView{}
	}
	return slices.Clone(p.views)
}

// Bindings lists every binding with whether it is valid.
func (p *Policy) Bindings() []BindingView {
	if p == nil {
		return []BindingView{}
	}
	return slices.Clone(p.bindings)
}
