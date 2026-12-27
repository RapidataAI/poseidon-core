package identity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Sign-in finds the person by subject, claims an unbound person once, and never lets an email
// that belongs to someone else's subject start a session.
func TestSignIn(t *testing.T) {
	ctx := context.Background()
	s := NewStore(dbtest.OpenDB(t).Pool)
	const iss = "https://idp.example"
	placeholder, err := s.pool.Exec(ctx, `INSERT INTO users (email, display_name) VALUES ('pat@example.com', 'Pat')`)
	if err != nil || placeholder.RowsAffected() != 1 {
		t.Fatal(err)
	}

	ids := map[string]string{}
	for _, tc := range []struct {
		name, sub, email string
		unverified       bool
		wantErr          error
		samePersonAs     string
	}{
		{name: "new email makes a person", sub: "s-ada", email: "Ada@Example.com "},
		{name: "same subject is the same person", sub: "s-ada", email: "ada@example.com", samePersonAs: "new email makes a person"},
		{name: "subject keeps the person across a rename", sub: "s-ada", email: "ada.l@example.com", samePersonAs: "new email makes a person"},
		{name: "a recycled email under a new subject is refused", sub: "s-imposter", email: "ada.l@example.com", wantErr: ErrEmailBound},
		{name: "an unverified email cannot claim an unbound person", sub: "s-pat0", email: "pat@example.com", unverified: true, wantErr: ErrEmailUnverified},
		{name: "an unbound person is claimed once", sub: "s-pat", email: "pat@example.com"},
		{name: "a second subject cannot claim them after", sub: "s-pat2", email: "pat@example.com", wantErr: ErrEmailBound},
		{name: "renaming onto someone else's email is refused", sub: "s-ada", email: "pat@example.com", wantErr: ErrEmailTaken},
		{name: "a non-ASCII address is refused", sub: "s-k", email: "Kate@example.com", wantErr: errAny},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, err := s.SignIn(ctx, iss, tc.sub, tc.email, "", !tc.unverified)
			switch {
			case tc.wantErr == errAny && err == nil, tc.wantErr != nil && tc.wantErr != errAny && !errors.Is(err, tc.wantErr):
				t.Fatalf("SignIn = %+v, %v; want %v", u, err, tc.wantErr)
			case tc.wantErr == nil && err != nil:
				t.Fatalf("SignIn: %v", err)
			case tc.wantErr != nil:
				return
			}
			if u.Email != Normalize(tc.email) || u.Handle == "" {
				t.Fatalf("SignIn = %+v, want email %q and a handle", u, Normalize(tc.email))
			}
			ids[tc.name] = u.ID
			if tc.samePersonAs != "" && u.ID != ids[tc.samePersonAs] {
				t.Fatalf("person = %s, want %s", u.ID, ids[tc.samePersonAs])
			}
			if got, ok, err := s.ByIdentity(ctx, KindOIDC, iss, tc.sub); err != nil || !ok || got.ID != u.ID {
				t.Fatalf("ByIdentity = %+v, %v, %v", got, ok, err)
			}
		})
	}

	ada := ids["new email makes a person"]
	gh := moduleapi.Account{Kind: "github", Issuer: "github.com", ExternalID: "42", Label: "ada-gh"}
	for _, tc := range []struct {
		name    string
		user    string
		acct    moduleapi.Account
		wantErr error
	}{
		{name: "link an account", user: ada, acct: gh},
		{name: "relinking refreshes its label", user: ada, acct: moduleapi.Account{Kind: "github", Issuer: "github.com", ExternalID: "42", Label: "ada-renamed"}},
		{name: "another person cannot take it", user: ids["an unbound person is claimed once"], acct: gh, wantErr: moduleapi.ErrAccountTaken},
		{name: "a second account of a kind is refused", user: ada, acct: moduleapi.Account{Kind: "github", Issuer: "github.com", ExternalID: "43"}, wantErr: moduleapi.ErrAccountKindLinked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.Link(ctx, tc.user, tc.acct); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Link = %v, want %v", err, tc.wantErr)
			}
		})
	}
	list, err := s.List(ctx, ada)
	if err != nil || len(list) != 2 || list[1].Label != "ada-renamed" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if ok, err := s.Unlink(ctx, ada, list[0]); ok || err != nil {
		t.Fatalf("Unlink(sign-in) = %v, %v; want refused", ok, err)
	}
	if ok, err := s.Unlink(ctx, ada, gh); !ok || err != nil {
		t.Fatalf("Unlink(github) = %v, %v", ok, err)
	}
	if err := s.Link(ctx, ada, gh); err != nil {
		t.Fatal(err)
	}

	pat := ids["an unbound person is claimed once"]
	draw := func(t *testing.T) string {
		code, exp, err := s.NewLinkCode(ctx, pat)
		if err != nil || len(code) != linkCodeLen || !exp.After(time.Now()) {
			t.Fatalf("NewLinkCode = %q, %v, %v", code, exp, err)
		}
		return code
	}
	chat := moduleapi.Account{Kind: "example-chat", Issuer: "chat.example.com", ExternalID: "7", Label: "Pat"}
	spent := draw(t)
	expired := draw(t)
	if _, err := s.pool.Exec(ctx, `UPDATE account_link_codes SET expires_at = now() - interval '1 second' WHERE code_hash = $1`, hashLinkCode(expired)); err != nil {
		t.Fatal(err)
	}
	refused := draw(t)
	for _, tc := range []struct {
		name    string
		code    string
		acct    moduleapi.Account
		wantErr error
	}{
		{name: "a code links the account to whoever drew it", code: spent, acct: chat},
		{name: "a spent code does not work twice", code: spent, acct: moduleapi.Account{Kind: "slack", Issuer: "T1", ExternalID: "U1"}, wantErr: moduleapi.ErrLinkCodeInvalid},
		{name: "an expired code is refused", code: expired, acct: moduleapi.Account{Kind: "slack", Issuer: "T1", ExternalID: "U1"}, wantErr: moduleapi.ErrLinkCodeInvalid},
		{name: "an account another person holds is refused", code: refused, acct: gh, wantErr: moduleapi.ErrAccountTaken},
		{name: "and that refusal spent the code", code: refused, acct: moduleapi.Account{Kind: "slack", Issuer: "T1", ExternalID: "U1"}, wantErr: moduleapi.ErrLinkCodeInvalid},
		{name: "the sign-in kind never links by code", code: "", acct: moduleapi.Account{Kind: KindOIDC, Issuer: iss, ExternalID: "s-x"}, wantErr: errAny},
		{name: "a typed code ignores case, spaces and dashes", code: "typed", acct: moduleapi.Account{Kind: "slack", Issuer: "T1", ExternalID: "U1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			switch tc.code {
			case "":
				tc.code = draw(t)
			case "typed":
				c := draw(t)
				tc.code = strings.ToLower(c[:4]) + " - " + c[4:]
			}
			u, err := s.RedeemLinkCode(ctx, tc.code, tc.acct)
			switch {
			case tc.wantErr == errAny:
				if err == nil {
					t.Fatalf("RedeemLinkCode = %+v, nil; want an error", u)
				}
			case !errors.Is(err, tc.wantErr):
				t.Fatalf("RedeemLinkCode = %+v, %v; want %v", u, err, tc.wantErr)
			case err == nil && u.ID != pat:
				t.Fatalf("linked to %s, want %s", u.ID, pat)
			}
		})
	}
}

var errAny = errors.New("any error")
