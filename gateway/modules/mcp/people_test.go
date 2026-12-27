package mcp

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// emailPeople is everyone who ever signed in, each named in these tests by an id equal to their email.
type emailPeople struct{ moduleapi.Users }

func (emailPeople) Lookup(_ context.Context, email string) (moduleapi.User, bool, error) {
	email = moduleapi.NormalizeEmail(email)
	return moduleapi.User{ID: email, Email: email}, email != "" && email != "nobody@example.com", nil
}

func (emailPeople) ByID(_ context.Context, ids []string) (map[string]moduleapi.User, error) {
	out := map[string]moduleapi.User{}
	for _, id := range ids {
		out[id] = moduleapi.User{ID: id, Email: id}
	}
	return out, nil
}
