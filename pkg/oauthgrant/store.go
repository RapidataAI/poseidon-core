package oauthgrant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Grant data keys. The vault keeps each grant apart from the usercreds Secret: no
// CredentialRef ever names it, so no code path can mount it into a pod.
const (
	keyClientID     = "client-id"
	keyAccessToken  = "access-token"
	keyRefreshToken = "refresh-token"
	keyExpiresAt    = "expires-at"
	keyConnectedAt  = "connected-at"
	keyBoundTo      = "bound-to"
	keyFailedAt     = "refresh-failed-at"
	keyFailure      = "refresh-failure"
)

// refreshSkew is how close to expiry a token is renewed on read. The proxy
// forwards within milliseconds of the read, so it only covers the round trip.
const refreshSkew = 2 * time.Minute

// ErrNotConnected means the user has no usable grant: never connected, or the
// grant can no longer be renewed and they have to reconnect.
var ErrNotConnected = errors.New("oauthgrant: account not connected")

// Why a stored grant stopped serving (Lapse.Reason).
const (
	// LapseMoved: the server's url or token endpoint changed since the grant was made for it.
	LapseMoved = "moved"
	// LapseExpired: the access token expired and the grant carries no refresh token.
	LapseExpired = "expired"
	// LapseRefused: the authorization server refused to renew the grant.
	LapseRefused = "refused"
	// LapseRevoked: a refusal whose own words say the grant was revoked.
	LapseRevoked = "revoked"
)

// Lapse says why a grant the person did make no longer serves; none means they never connected.
type Lapse struct {
	Reason string     `json:"reason"`
	At     *time.Time `json:"at,omitempty"`
	// Detail is the authorization server's own words, or the binding the grant was made for.
	Detail string `json:"detail,omitempty"`
}

// LapsedError is ErrNotConnected for a grant that existed.
type LapsedError struct{ Lapse Lapse }

func (e *LapsedError) Error() string {
	return fmt.Sprintf("%v: grant %s: %s", ErrNotConnected, e.Lapse.Reason, e.Lapse.Detail)
}

func (e *LapsedError) Unwrap() error { return ErrNotConnected }

// LapseOf is why err's grant stopped serving, or nil when err names none.
func LapseOf(err error) *Lapse {
	if le, ok := errors.AsType[*LapsedError](err); ok {
		return &le.Lapse
	}
	return nil
}

// Refresher renews a grant; Client.Refresh in production.
type Refresher func(ctx context.Context, clientID, refreshToken string) (Token, error)

// Status is what the dashboard shows. It never carries token bytes.
type Status struct {
	Available   bool       `json:"available"`
	Connected   bool       `json:"connected"`
	ConnectedAt *time.Time `json:"connectedAt,omitempty"`
	// Lapse is set when a grant was made but no longer serves; Connected stays as it was so a
	// running session is not restarted over it.
	Lapse *Lapse `json:"lapse,omitempty"`
}

// Store keeps each user's grant for one provider in the gateway's secret vault, under the
// provider's id.
type Store struct {
	name    string
	vault   moduleapi.SecretVault
	refresh Refresher
	// Bind, when set, ties each grant to what it was granted for: one bound to anything else reads as
	// not connected, so a changed server url cannot carry the token away. A grant with none takes Bind on use.
	Bind string
	// Now is the clock tokens expire against; tests move it.
	Now func() time.Time
}

// NewStore builds the Store for provider name. refresh may be nil in tests
// that never renew.
func NewStore(name string, vault moduleapi.SecretVault, refresh Refresher) *Store {
	return &Store{name: name, vault: vault, refresh: refresh, Now: time.Now}
}

func (s *Store) get(ctx context.Context, userID string) (*moduleapi.VaultEntry, error) {
	e, ok, err := s.vault.Get(ctx, s.name, userID)
	if err != nil {
		return nil, fmt.Errorf("oauthgrant: get secret: %w", err)
	}
	if !ok {
		return nil, nil
	}
	return &e, nil
}

// Status reports whether userID has a stored grant. A Secret the vault did not write under
// the grant's name reads as not connected; connecting then fails instead of taking it over.
func (s *Store) Status(ctx context.Context, userID string) (Status, error) {
	sec, err := s.get(ctx, userID)
	if errors.Is(err, moduleapi.ErrVaultForeign) {
		slog.WarnContext(ctx, "oauthgrant: a secret the vault did not write holds this grant's name",
			"provider", s.name, "error", err)
		return Status{Available: true}, nil
	}
	if err != nil || sec == nil {
		return Status{Available: true}, err
	}
	if !s.boundHere(sec) {
		return Status{Available: true, Lapse: s.moved(sec)}, nil
	}
	st := Status{Available: true, Connected: len(sec.Data[keyRefreshToken]) > 0 || len(sec.Data[keyAccessToken]) > 0}
	if ts, perr := time.Parse(time.RFC3339, string(sec.Data[keyConnectedAt])); perr == nil {
		st.ConnectedAt = &ts
	}
	if st.Connected {
		st.Lapse = s.lapse(sec)
	}
	return st, nil
}

// lapse reads a stored grant's recorded refusal, or its expiry when it cannot renew.
func (s *Store) lapse(sec *moduleapi.VaultEntry) *Lapse {
	if at := parseStamp(sec.Data[keyFailedAt]); at != nil {
		return refusal(*at, string(sec.Data[keyFailure]))
	}
	if exp := parseExpiry(sec.Data[keyExpiresAt]); len(sec.Data[keyRefreshToken]) == 0 && !exp.IsZero() &&
		!s.Now().Before(exp) {
		return &Lapse{Reason: LapseExpired, At: &exp, Detail: "the grant carries no refresh token"}
	}
	return nil
}

func (s *Store) moved(sec *moduleapi.VaultEntry) *Lapse {
	return &Lapse{Reason: LapseMoved, At: parseStamp(sec.Data[keyConnectedAt]),
		Detail: "made for " + string(sec.Data[keyBoundTo]) + "; the server is now " + s.Bind}
}

func refusal(at time.Time, detail string) *Lapse {
	reason := LapseRefused
	if d := strings.ToLower(detail); strings.Contains(d, "revoked") && !strings.Contains(d, "expired") {
		reason = LapseRevoked
	}
	return &Lapse{Reason: reason, At: &at, Detail: detail}
}

func parseStamp(raw []byte) *time.Time {
	ts, err := time.Parse(time.RFC3339, string(raw))
	if err != nil {
		return nil
	}
	return &ts
}

// Save stores a freshly authorized grant, replacing any earlier one.
func (s *Store) Save(ctx context.Context, userID string, tok Token) error {
	if strings.TrimSpace(userID) == "" || tok.AccessToken == "" || tok.ClientID == "" {
		return fmt.Errorf("oauthgrant: refusing to store an incomplete grant")
	}
	sec, err := s.get(ctx, userID)
	if err != nil {
		return err
	}
	data := map[string][]byte{keyConnectedAt: []byte(s.Now().UTC().Format(time.RFC3339))}
	if s.Bind != "" {
		data[keyBoundTo] = []byte(s.Bind)
	}
	writeToken(data, tok)
	e := moduleapi.VaultEntry{Kind: s.name, UserID: userID, Data: data}
	if sec != nil {
		e.Version = sec.Version
	}
	return s.vault.Put(ctx, e)
}

// Delete removes userID's grant. Deleting nothing is not an error.
func (s *Store) Delete(ctx context.Context, userID string) error {
	if err := s.vault.Delete(ctx, s.name, userID); err != nil {
		return fmt.Errorf("oauthgrant: delete secret: %w", err)
	}
	return nil
}

// AccessToken returns a usable access token for userID, renewing it near expiry
// and persisting the rotated pair before handing it out.
func (s *Store) AccessToken(ctx context.Context, userID string) (string, error) {
	sec, err := s.get(ctx, userID)
	if err != nil {
		return "", err
	}
	if sec == nil {
		return "", ErrNotConnected
	}
	if s.Bind != "" && len(sec.Data[keyBoundTo]) == 0 {
		sec.Data[keyBoundTo] = []byte(s.Bind)
		if err := s.vault.Put(ctx, *sec); err != nil && !errors.Is(err, moduleapi.ErrVaultConflict) {
			return "", fmt.Errorf("oauthgrant: bind grant: %w", err)
		}
		if sec, err = s.get(ctx, userID); err != nil || sec == nil {
			return "", errors.Join(ErrNotConnected, err)
		}
	}
	if !s.boundHere(sec) {
		return "", &LapsedError{Lapse: *s.moved(sec)}
	}
	access := string(sec.Data[keyAccessToken])
	exp := parseExpiry(sec.Data[keyExpiresAt])
	if access != "" && (exp.IsZero() || s.Now().Add(refreshSkew).Before(exp)) {
		return access, nil
	}
	return s.renew(ctx, sec)
}

func (s *Store) renew(ctx context.Context, sec *moduleapi.VaultEntry) (string, error) {
	presented := string(sec.Data[keyRefreshToken])
	if s.refresh == nil || presented == "" {
		if l := s.lapse(sec); l != nil {
			return "", &LapsedError{Lapse: *l}
		}
		return "", ErrNotConnected
	}
	tok, err := s.refresh(ctx, string(sec.Data[keyClientID]), presented)
	if err != nil {
		if errors.Is(err, ErrRejected) {
			return "", &LapsedError{Lapse: *s.recordRefusal(ctx, sec, err)}
		}
		return "", err
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = presented
	}
	delete(sec.Data, keyFailedAt)
	delete(sec.Data, keyFailure)
	writeToken(sec.Data, tok)
	if uerr := s.vault.Put(ctx, *sec); uerr != nil {
		// Another replica renewed first; its pair is the live one, and ours
		// would re-present a refresh token it already consumed.
		if fresh, ferr := s.get(ctx, sec.UserID); ferr == nil && fresh != nil && s.boundHere(fresh) &&
			string(fresh.Data[keyRefreshToken]) != presented && len(fresh.Data[keyAccessToken]) > 0 {
			return string(fresh.Data[keyAccessToken]), nil
		}
		slog.WarnContext(ctx, "oauthgrant: renewed grant but failed to persist it", "provider", s.name, "error", uerr)
	}
	return tok.AccessToken, nil
}

// recordRefusal keeps when renewal was first refused, and why, so Status and the proxy can say so.
// The grant stays: a refusal that turns out transient renews on the next read and clears it.
func (s *Store) recordRefusal(ctx context.Context, sec *moduleapi.VaultEntry, err error) *Lapse {
	detail := strings.TrimSpace(strings.TrimPrefix(err.Error(), ErrRejected.Error()+":"))
	if len(detail) > 300 {
		detail = detail[:300]
	}
	if at := parseStamp(sec.Data[keyFailedAt]); at != nil {
		return refusal(*at, detail)
	}
	now := s.Now().UTC().Truncate(time.Second)
	slog.WarnContext(ctx, "oauthgrant: renewal refused; the person has to reconnect", "provider", s.name,
		"user", sec.UserID, "error", detail)
	sec.Data[keyFailedAt] = []byte(now.Format(time.RFC3339))
	sec.Data[keyFailure] = []byte(detail)
	if perr := s.vault.Put(ctx, *sec); perr != nil {
		slog.WarnContext(ctx, "oauthgrant: recording a refused renewal failed", "provider", s.name, "error", perr)
	}
	return refusal(now, detail)
}

func writeToken(data map[string][]byte, tok Token) {
	if tok.ClientID != "" {
		data[keyClientID] = []byte(tok.ClientID)
	}
	data[keyAccessToken] = []byte(tok.AccessToken)
	if tok.RefreshToken != "" {
		data[keyRefreshToken] = []byte(tok.RefreshToken)
	}
	if tok.ExpiresAt.IsZero() {
		delete(data, keyExpiresAt)
	} else {
		data[keyExpiresAt] = []byte(tok.ExpiresAt.UTC().Format(time.RFC3339))
	}
}

// boundHere reports whether sec may serve s.Bind: it is bound to it, or to nothing yet.
func (s *Store) boundHere(sec *moduleapi.VaultEntry) bool {
	b := string(sec.Data[keyBoundTo])
	return s.Bind == "" || b == "" || b == s.Bind
}

// parseExpiry treats an unparseable stamp as already expired, forcing a renewal.
func parseExpiry(raw []byte) time.Time {
	if len(raw) == 0 {
		return time.Time{}
	}
	ts, err := time.Parse(time.RFC3339, string(raw))
	if err != nil {
		return time.Unix(0, 0)
	}
	return ts
}
