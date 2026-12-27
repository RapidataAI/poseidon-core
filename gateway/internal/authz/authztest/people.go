// Package authztest is the gateway's policy for tests, over a real SubjectSource.
package authztest

import (
	"context"
	"slices"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Everyone is the group People puts each person SetRoles did not name in; a binding makes it member.
const Everyone = "authztest-everyone"

// People is src's people as a deployment that binds its whole IdP group to member sees them, with admins in
// gateway.authz.admins and the people SetRoles named holding exactly the roles it gave.
type People struct {
	src    authz.SubjectSource
	admins []string

	mu     sync.Mutex
	roles  map[string][]string
	policy authz.PolicyHolder
}

// New is People over src with admins listed in gateway.authz.admins.
func New(src authz.SubjectSource, admins ...string) *People {
	p := &People{src: src, admins: admins, roles: map[string][]string{}}
	p.compile()
	return p
}

// SubjectByID implements authz.SubjectSource.
func (p *People) SubjectByID(ctx context.Context, userID string) (authz.Subject, error) {
	sub, err := p.src.SubjectByID(ctx, userID)
	if err != nil || sub.Email == "" {
		return sub, err
	}
	p.mu.Lock()
	_, named := p.roles[moduleapi.NormalizeEmail(sub.Email)]
	p.mu.Unlock()
	if !named {
		sub.Groups = append(slices.Clone(sub.Groups), Everyone)
		if sub.GroupsAt.IsZero() {
			sub.GroupsAt = time.Now()
		}
	}
	return sub, nil
}

// Service is the gateway's policy over these people; a later SetRoles applies to it too.
func (p *People) Service() authz.Service {
	return authz.Service{Subjects: p, Capabilities: &authz.Capabilities{}, Bindings: &p.policy}
}

// SetRoles binds email to exactly roles, taking them out of Everyone; none leaves them no role.
func (p *People) SetRoles(email string, roles ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.roles[moduleapi.NormalizeEmail(email)] = slices.Clone(roles)
	p.compile()
}

func (p *People) compile() {
	bindings := []v1alpha1.PoseidonRoleBinding{binding("everyone", authz.RoleMember,
		v1alpha1.Subject{Kind: v1alpha1.SubjectGroup, Name: Everyone})}
	for email, roles := range p.roles {
		for _, r := range roles {
			bindings = append(bindings, binding(email+"-"+r, r, v1alpha1.Subject{Kind: v1alpha1.SubjectUser, Name: email}))
		}
	}
	p.policy.Store(authz.Compile(nil, p.admins, nil, bindings))
}

func binding(name, role string, subject v1alpha1.Subject) v1alpha1.PoseidonRoleBinding {
	return v1alpha1.PoseidonRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.PoseidonRoleBindingSpec{RoleRef: role, Subjects: []v1alpha1.Subject{subject}}}
}
