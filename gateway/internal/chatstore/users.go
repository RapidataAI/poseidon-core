package chatstore

import (
	"context"
	"errors"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/identity"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Users is moduleapi.Users over the users and user_identities tables.
type Users struct {
	Store *Store
	// Identities resolves and links accounts. Without it ByIdentity finds nobody and linking fails.
	Identities *identity.Store
}

var _ moduleapi.Users = Users{}

var errNoIdentities = errors.New("chatstore: account linking is not wired")

// Lookup implements moduleapi.Users.
func (u Users) Lookup(ctx context.Context, email string) (moduleapi.User, bool, error) {
	email = moduleapi.NormalizeEmail(email)
	if email == "" {
		return moduleapi.User{}, false, nil
	}
	rows, err := u.Store.q.GetUsersByEmails(ctx, []string{email})
	if err != nil || len(rows) == 0 {
		return moduleapi.User{}, false, err
	}
	r := rows[0]
	return moduleapi.User{ID: db.FormatUUID(r.ID), Email: r.Email, Name: r.DisplayName, Handle: r.Handle}, true, nil
}

// Ensure implements moduleapi.Users.
func (u Users) Ensure(ctx context.Context, email, name string) (moduleapi.User, error) {
	email = moduleapi.NormalizeEmail(email)
	if email == "" {
		return moduleapi.User{}, errors.New("chatstore: Users.Ensure requires an email")
	}
	if strings.TrimSpace(name) == "" {
		name = email
	}
	row, err := u.Store.q.InsertUserKeepingName(ctx, sqlc.InsertUserKeepingNameParams{Email: email, DisplayName: name})
	if err != nil {
		return moduleapi.User{}, err
	}
	return moduleapi.User{ID: db.FormatUUID(row.ID), Email: row.Email, Name: row.DisplayName, Handle: row.Handle}, nil
}

// ByID implements moduleapi.Users.
func (u Users) ByID(ctx context.Context, ids []string) (map[string]moduleapi.User, error) {
	out := map[string]moduleapi.User{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := u.Store.q.GetUsersByIDs(ctx, uuids(ids))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		id := db.FormatUUID(r.ID)
		out[id] = moduleapi.User{ID: id, Email: r.Email, Name: r.DisplayName, Handle: r.Handle}
	}
	return out, nil
}

// ByEmail implements moduleapi.Users.
func (u Users) ByEmail(ctx context.Context, emails []string) (map[string]moduleapi.User, error) {
	out := map[string]moduleapi.User{}
	normalized := make([]string, 0, len(emails))
	for _, e := range emails {
		if n := moduleapi.NormalizeEmail(e); n != "" {
			normalized = append(normalized, n)
		}
	}
	if len(normalized) == 0 {
		return out, nil
	}
	rows, err := u.Store.q.GetUsersByEmails(ctx, normalized)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.Email] = moduleapi.User{ID: db.FormatUUID(r.ID), Email: r.Email, Name: r.DisplayName, Handle: r.Handle}
	}
	return out, nil
}

// All implements moduleapi.Users.
func (u Users) All(ctx context.Context) ([]moduleapi.User, error) {
	rows, err := u.Store.q.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]moduleapi.User, len(rows))
	for i, r := range rows {
		out[i] = moduleapi.User{ID: db.FormatUUID(r.ID), Email: r.Email, Name: r.DisplayName, Handle: r.Handle, Created: r.CreatedAt.Time}
	}
	return out, nil
}

// ByIdentity implements moduleapi.Users.
func (u Users) ByIdentity(ctx context.Context, kind, issuer, externalID string) (moduleapi.User, bool, error) {
	if u.Identities == nil {
		return moduleapi.User{}, false, nil
	}
	return u.Identities.ByIdentity(ctx, kind, issuer, externalID)
}

// Link implements moduleapi.Users.
func (u Users) Link(ctx context.Context, userID string, acct moduleapi.Account) error {
	if u.Identities == nil {
		return errNoIdentities
	}
	return u.Identities.Link(ctx, userID, acct)
}

// RedeemLinkCode implements moduleapi.Users.
func (u Users) RedeemLinkCode(ctx context.Context, code string, acct moduleapi.Account) (moduleapi.User, error) {
	if u.Identities == nil {
		return moduleapi.User{}, errNoIdentities
	}
	return u.Identities.RedeemLinkCode(ctx, code, acct)
}
