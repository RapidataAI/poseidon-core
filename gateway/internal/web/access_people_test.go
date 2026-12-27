package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
)

type subjectsByID map[string]authz.Subject

func (s subjectsByID) SubjectByID(_ context.Context, id string) (authz.Subject, error) {
	return s[id], nil
}

func TestHandlePeopleLeavesOutPeopleNotSeenLately(t *testing.T) {
	now := time.Now()
	people := []authz.Subject{
		{Email: "admin@example.com"},
		{Email: "member@example.com", Groups: []string{"staff"}, GroupsAt: now.Add(-time.Hour)},
		{Email: "locked-out@example.com", GroupsAt: now.Add(-time.Hour)},
		{Email: "expired@example.com", Groups: []string{"staff"}, GroupsAt: now.Add(-30 * 24 * time.Hour)},
		{Email: "never-synced@example.com"},
	}
	staff := v1alpha1.PoseidonRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "staff"},
		Spec: v1alpha1.PoseidonRoleBindingSpec{RoleRef: authz.RoleMember,
			Subjects: []v1alpha1.Subject{{Kind: v1alpha1.SubjectGroup, Name: "staff"}}}}
	holder := &authz.PolicyHolder{}
	holder.Store(authz.Compile(nil, []string{"admin@example.com"}, nil, []v1alpha1.PoseidonRoleBinding{staff}))
	policy := &authz.Service{Subjects: subjectsByID{"admin-id": people[0]}, Capabilities: &authz.Capabilities{},
		Bindings: holder, GroupsMaxAge: 7 * 24 * time.Hour}
	a := Access{Bindings: holder, Policy: policy,
		Subjects: func(context.Context) ([]authz.Subject, error) { return people, nil }}

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"admin@example.com", "member@example.com", "locked-out@example.com"}},
		{"?email=never-synced@example.com", []string{"never-synced@example.com"}},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/access/people"+tc.query, nil)
		req = req.WithContext(auth.WithUser(req.Context(), &auth.User{ID: "admin-id", Email: "admin@example.com"}))
		rec := httptest.NewRecorder()
		a.HandlePeople(rec, req)
		var got []accessPerson
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", tc.query, rec.Code, rec.Body)
		}
		emails := []string{}
		for _, p := range got {
			emails = append(emails, p.Email)
		}
		if !slices.Equal(emails, tc.want) {
			t.Errorf("%q: people = %v, want %v", tc.query, emails, tc.want)
		}
	}
}
