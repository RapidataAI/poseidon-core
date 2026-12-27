// Package identity resolves the accounts people sign in or speak with to their users row.
package identity

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// KindOIDC is the dashboard's sign-in account; its issuer is the configured OIDC issuer.
const KindOIDC = "oidc"

var (
	// ErrEmailBound is a sign-in whose email belongs to a person already bound to another subject:
	// a recycled or reassigned address, which must never inherit that person.
	ErrEmailBound = errors.New("identity: email belongs to another account")
	// ErrEmailUnverified is an email the IdP did not verify reaching for an existing person.
	ErrEmailUnverified = errors.New("identity: an unverified email cannot claim an existing person")
	// ErrEmailTaken is a sign-in renaming its person to an email another person holds.
	ErrEmailTaken = errors.New("identity: email already used by another person")
)

// Store reads and writes user_identities.
type Store struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

// NewStore returns a Store on pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool, q: sqlc.New(pool)} }

// Normalize is email as every row stores it; "" for anything that is not one plain ASCII address.
func Normalize(email string) string { return moduleapi.NormalizeEmail(email) }

// ParseEmail is a sign-in's email normalized, refusing a non-ASCII, display-name or path-like address.
func ParseEmail(email string) (string, error) {
	norm := Normalize(email)
	if norm == "" {
		return "", fmt.Errorf("identity: %q is not a plain ASCII email address", email)
	}
	if a, err := mail.ParseAddress(norm); err != nil || a.Address != norm {
		return "", fmt.Errorf("identity: %q is not a plain email address", email)
	}
	return norm, nil
}

// SignIn resolves an OIDC login to its person: by subject first; an unbound person with the
// verified email is claimed once; a new email makes a new person.
func (s *Store) SignIn(ctx context.Context, issuer, sub, email, name string, verified bool) (moduleapi.User, error) {
	norm, err := ParseEmail(email)
	if err != nil {
		return moduleapi.User{}, err
	}
	if strings.TrimSpace(sub) == "" {
		return moduleapi.User{}, errors.New("identity: sign-in without a subject")
	}
	if name = strings.TrimSpace(name); name == "" {
		name = norm
	}
	u, err := s.signInOnce(ctx, issuer, sub, norm, name, verified)
	if isUniqueViolation(err) || errors.Is(err, ErrEmailBound) {
		// A concurrent first sign-in bound the person first; the second pass finds them by subject.
		u, err = s.signInOnce(ctx, issuer, sub, norm, name, verified)
	}
	return u, err
}

func (s *Store) signInOnce(ctx context.Context, issuer, sub, norm, name string, verified bool) (moduleapi.User, error) {
	var out moduleapi.User
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		row, err := q.GetUserByIdentity(ctx, sqlc.GetUserByIdentityParams{Kind: KindOIDC, Issuer: issuer, ExternalID: sub})
		switch {
		case err == nil:
			u, err := q.UpdateUserContact(ctx, sqlc.UpdateUserContactParams{ID: row.ID, Email: norm, DisplayName: name})
			if isUniqueViolation(err) {
				return ErrEmailTaken
			}
			if err != nil {
				return err
			}
			out = userOf(u.ID, u.Email, u.DisplayName, u.Handle)
			return q.RelabelIdentity(ctx, sqlc.RelabelIdentityParams{Kind: KindOIDC, Issuer: issuer, ExternalID: sub, Label: norm})
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		existing, err := q.GetUserForUpdateByEmail(ctx, norm)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			u, err := q.InsertSignedInUser(ctx, sqlc.InsertSignedInUserParams{Email: norm, DisplayName: name})
			if err != nil {
				return err
			}
			out = userOf(u.ID, u.Email, u.DisplayName, u.Handle)
		case err != nil:
			return err
		default:
			bound, err := q.UserHasIdentityKind(ctx, sqlc.UserHasIdentityKindParams{UserID: existing.ID, Kind: KindOIDC, Issuer: issuer})
			if err != nil {
				return err
			}
			if bound {
				return ErrEmailBound
			}
			if !verified {
				return ErrEmailUnverified
			}
			u, err := q.UpdateUserContact(ctx, sqlc.UpdateUserContactParams{ID: existing.ID, Email: norm, DisplayName: name})
			if err != nil {
				return err
			}
			out = userOf(u.ID, u.Email, u.DisplayName, u.Handle)
		}
		uid, _ := db.ParseUUID(out.ID)
		n, err := q.InsertIdentity(ctx, sqlc.InsertIdentityParams{UserID: uid, Kind: KindOIDC, Issuer: issuer, ExternalID: sub, Label: norm})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrEmailBound
		}
		return nil
	})
	return out, err
}

// ByIdentity is the person who linked account (kind, issuer, externalID).
func (s *Store) ByIdentity(ctx context.Context, kind, issuer, externalID string) (moduleapi.User, bool, error) {
	u, err := s.q.GetUserByIdentity(ctx, sqlc.GetUserByIdentityParams{Kind: kind, Issuer: issuer, ExternalID: externalID})
	if errors.Is(err, pgx.ErrNoRows) {
		return moduleapi.User{}, false, nil
	}
	if err != nil {
		return moduleapi.User{}, false, err
	}
	return userOf(u.ID, u.Email, u.DisplayName, u.Handle), true, nil
}

// Link records that userID proved account id is theirs; a refreshed label is kept. An account
// another person holds is moduleapi.ErrAccountTaken, and nothing changes.
func (s *Store) Link(ctx context.Context, userID string, id moduleapi.Account) error {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return fmt.Errorf("identity: user %q: %w", userID, err)
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return linkIn(ctx, s.q.WithTx(tx), uid, id) })
}

// RedeemLinkCode links id to the person who drew code, spending the code whatever the outcome.
func (s *Store) RedeemLinkCode(ctx context.Context, code string, id moduleapi.Account) (moduleapi.User, error) {
	row, err := s.q.TakeLinkCode(ctx, hashLinkCode(code))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !row.ExpiresAt.Time.After(time.Now())) {
		return moduleapi.User{}, moduleapi.ErrLinkCodeInvalid
	}
	if err != nil {
		return moduleapi.User{}, err
	}
	var out moduleapi.User
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := linkIn(ctx, q, row.UserID, id); err != nil {
			return err
		}
		u, err := q.GetUserByID(ctx, row.UserID)
		out = userOf(u.ID, u.Email, u.DisplayName, u.Handle)
		return err
	})
	return out, err
}

// NewLinkCode draws a single-use code userID posts from a channel account to link it.
func (s *Store) NewLinkCode(ctx context.Context, userID string) (string, time.Time, error) {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("identity: user %q: %w", userID, err)
	}
	code, err := randomLinkCode()
	if err != nil {
		return "", time.Time{}, err
	}
	expires := time.Now().Add(LinkCodeTTL)
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.InsertLinkCode(ctx, sqlc.InsertLinkCodeParams{CodeHash: hashLinkCode(code), UserID: uid,
			ExpiresAt: pgtype.Timestamptz{Time: expires, Valid: true}}); err != nil {
			return err
		}
		return q.PruneLinkCodes(ctx, sqlc.PruneLinkCodesParams{UserID: uid, Keep: linkCodesKept})
	})
	return code, expires, err
}

func linkIn(ctx context.Context, q *sqlc.Queries, uid pgtype.UUID, id moduleapi.Account) error {
	if id.Kind == "" || id.Issuer == "" || id.ExternalID == "" {
		return errors.New("identity: link needs kind, issuer and external id")
	}
	if id.Kind == KindOIDC {
		return errors.New("identity: the sign-in account links only at sign-in")
	}
	n, err := q.InsertIdentity(ctx, sqlc.InsertIdentityParams{UserID: uid, Kind: id.Kind, Issuer: id.Issuer, ExternalID: id.ExternalID, Label: id.Label})
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	owner, err := q.GetIdentityOwner(ctx, sqlc.GetIdentityOwnerParams{Kind: id.Kind, Issuer: id.Issuer, ExternalID: id.ExternalID})
	if errors.Is(err, pgx.ErrNoRows) {
		return moduleapi.ErrAccountKindLinked
	}
	if err != nil {
		return err
	}
	if owner != uid {
		return moduleapi.ErrAccountTaken
	}
	if id.Label == "" {
		return nil
	}
	return q.RelabelIdentity(ctx, sqlc.RelabelIdentityParams{Kind: id.Kind, Issuer: id.Issuer, ExternalID: id.ExternalID, Label: id.Label})
}

// List is every account userID linked, oldest first.
func (s *Store) List(ctx context.Context, userID string) ([]moduleapi.Account, error) {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return nil, nil
	}
	rows, err := s.q.ListUserIdentities(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]moduleapi.Account, 0, len(rows))
	for _, r := range rows {
		out = append(out, moduleapi.Account{Kind: r.Kind, Issuer: r.Issuer, ExternalID: r.ExternalID, Label: r.Label, LinkedAt: r.LinkedAt.Time})
	}
	return out, nil
}

// Unlink drops one of userID's accounts; ok is false when it is not theirs or is their sign-in.
func (s *Store) Unlink(ctx context.Context, userID string, id moduleapi.Account) (bool, error) {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return false, nil
	}
	n, err := s.q.DeleteUserIdentity(ctx, sqlc.DeleteUserIdentityParams{UserID: uid, Kind: id.Kind, Issuer: id.Issuer, ExternalID: id.ExternalID})
	return n == 1, err
}

func userOf(id pgtype.UUID, email, name, handle string) moduleapi.User {
	return moduleapi.User{ID: db.FormatUUID(id), Email: email, Name: name, Handle: handle}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation
}
