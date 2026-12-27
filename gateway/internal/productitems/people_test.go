package productitems

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ensureUser upserts email's users row as a sign-in would, for tests that need an owner.
func (s *Store) ensureUser(ctx context.Context, email, name string) (pgtype.UUID, error) {
	if name == "" {
		name = email
	}
	u, err := s.q.InsertUserKeepingName(ctx, sqlc.InsertUserKeepingNameParams{Email: moduleapi.NormalizeEmail(email), DisplayName: name})
	return u.ID, err
}

// person is email's users row as the Person a work record names.
func person(t *testing.T, s *Store, email, name string) moduleapi.Person {
	t.Helper()
	id, err := s.ensureUser(context.Background(), email, name)
	if err != nil {
		t.Fatal(err)
	}
	return moduleapi.Person{ID: db.FormatUUID(id), Email: email, Name: name}
}
