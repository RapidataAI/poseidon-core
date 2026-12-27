package chatstore

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

// Users.Ensure creates a missing person and never renames an existing one; Lookup
// finds them by any casing and Get by id. Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestUsersEnsureKeepsAnExistingNameIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	users := Users{Store: New(database)}

	if _, ok, err := users.Lookup(ctx, "users-ensure@example.com"); ok || err != nil {
		t.Fatalf("Lookup before Ensure = %v, %v", ok, err)
	}
	made, err := users.Ensure(ctx, " Users-Ensure@Example.com ", "")
	if err != nil || made.ID == "" || made.Email != "users-ensure@example.com" || made.Name != "users-ensure@example.com" {
		t.Fatalf("Ensure new = %+v, %v; want the normalized email as its name", made, err)
	}
	again, err := users.Ensure(ctx, made.Email, "Someone Else")
	if err != nil || again.ID != made.ID || again.Name != made.Name {
		t.Fatalf("Ensure existing = %+v, %v; want the same row, name kept", again, err)
	}
	found, ok, err := users.Lookup(ctx, "USERS-ENSURE@example.com")
	if err != nil || !ok || found != again {
		t.Fatalf("Lookup = %+v, %v, %v; want %+v", found, ok, err, again)
	}
	byID, err := users.ByID(ctx, []string{found.ID, "not-a-uuid", "00000000-0000-4000-8000-00000000dead"})
	if err != nil || len(byID) != 1 || byID[found.ID] != found {
		t.Fatalf("ByID = %+v, %v; want only %+v", byID, err, found)
	}
}
