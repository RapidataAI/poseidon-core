package moduletest

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// AllowAll is the default Authz: every capability allowed, everyone an admin.
type AllowAll struct{}

// Can implements moduleapi.Authz.
func (AllowAll) Can(context.Context, string, moduleapi.Capability) bool { return true }

// CanOn implements moduleapi.Authz.
func (AllowAll) CanOn(context.Context, string, moduleapi.Permission, string) bool { return true }

// Resources implements moduleapi.Authz.
func (AllowAll) Resources(context.Context, string, moduleapi.Permission) ([]string, bool) {
	return nil, true
}

// Paused implements moduleapi.Authz.
func (AllowAll) Paused(context.Context, string) error { return nil }

// Authz is a configurable fake policy: Deny refuses permissions per users.id; core's admin-default
// permissions and AdminOnly (a module's own) are held by Admins (users.id) alone; Maintenance pauses everyone
// but Admins.
type Authz struct {
	Deny        map[string][]moduleapi.Capability
	AdminOnly   []moduleapi.Permission
	Admins      []string
	Maintenance bool
}

// Paused implements moduleapi.Authz.
func (a Authz) Paused(ctx context.Context, userID string) error {
	if !a.Maintenance || a.Can(ctx, userID, moduleapi.PermManageMaintenance) {
		return nil
	}
	return moduleapi.ErrMaintenance
}

// coreAdminOnly are core's permissions whose default role is admin.
var coreAdminOnly = []moduleapi.Permission{
	moduleapi.CapManageSharedCredentials, moduleapi.PermManageMembers, moduleapi.PermManageSecrets,
	moduleapi.PermManageMaintenance, moduleapi.PermManageOrgPack, moduleapi.PermManageModuleSettings,
	moduleapi.PermOpenAnyChat,
}

// Can implements moduleapi.Authz.
func (a Authz) Can(_ context.Context, userID string, c moduleapi.Capability) bool {
	adminOnly := slices.Contains(coreAdminOnly, c) || slices.Contains(a.AdminOnly, c)
	if adminOnly && (userID == "" || !slices.Contains(a.Admins, userID)) {
		return false
	}
	return !slices.Contains(a.Deny[userID], c)
}

// CanOn implements moduleapi.Authz: Deny refuses a permission on every resource.
func (a Authz) CanOn(ctx context.Context, userID string, p moduleapi.Permission, _ string) bool {
	return a.Can(ctx, userID, p)
}

// Resources implements moduleapi.Authz: all resources unless Deny refuses the permission.
func (a Authz) Resources(ctx context.Context, userID string, p moduleapi.Permission) ([]string, bool) {
	return nil, a.Can(ctx, userID, p)
}

// MemUsers is an in-memory moduleapi.Users; the default without a database.
type MemUsers struct {
	mu       sync.Mutex
	byEmail  map[string]moduleapi.User
	accounts map[string]linkedAccount
	codes    map[string]string
}

type linkedAccount struct {
	userID string
	acct   moduleapi.Account
}

func accountKey(kind, issuer, externalID string) string {
	return kind + "\x00" + issuer + "\x00" + externalID
}

// DrawLinkCode is a code userID drew in Settings, for a test to post from a channel account.
func (m *MemUsers) DrawLinkCode(userID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.codes == nil {
		m.codes = map[string]string{}
	}
	code := "CODE" + strconv.Itoa(len(m.codes)+1)
	m.codes[code] = userID
	return code
}

// DrawDBLinkCode is DrawLinkCode against the test database the database fake reads.
func DrawDBLinkCode(ctx context.Context, pool *pgxpool.Pool, userID string) (string, error) {
	code := "C" + strconv.FormatInt(time.Now().UnixNano()%1e7, 10)
	_, err := pool.Exec(ctx, `INSERT INTO public.account_link_codes (code_hash, user_id, expires_at)
		VALUES ($1, $2::uuid, now() + interval '10 minutes')`, linkCodeHash(code), userID)
	return code, err
}

func linkCodeHash(code string) []byte {
	norm := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code)))
	sum := sha256.Sum256([]byte(norm))
	return sum[:]
}

// Lookup implements moduleapi.Users.
func (m *MemUsers) Lookup(_ context.Context, email string) (moduleapi.User, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.byEmail[moduleapi.NormalizeEmail(email)]
	return u, ok, nil
}

// Ensure implements moduleapi.Users.
func (m *MemUsers) Ensure(_ context.Context, email, name string) (moduleapi.User, error) {
	email = moduleapi.NormalizeEmail(email)
	if email == "" {
		return moduleapi.User{}, errors.New("moduletest: Users.Ensure requires an email")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if u, ok := m.byEmail[email]; ok {
		return u, nil
	}
	if m.byEmail == nil {
		m.byEmail = map[string]moduleapi.User{}
	}
	if strings.TrimSpace(name) == "" {
		name = email
	}
	id := "00000000-0000-0000-0000-" + pad12(len(m.byEmail)+1)
	u := moduleapi.User{ID: id, Email: email, Name: name, Handle: "usr-" + pad12(len(m.byEmail)+1), Created: time.Now()}
	m.byEmail[email] = u
	return u, nil
}

// ByID implements moduleapi.Users.
func (m *MemUsers) ByID(_ context.Context, ids []string) (map[string]moduleapi.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]moduleapi.User{}
	for _, u := range m.byEmail {
		if slices.Contains(ids, u.ID) {
			out[u.ID] = u
		}
	}
	return out, nil
}

// ByEmail implements moduleapi.Users.
func (m *MemUsers) ByEmail(_ context.Context, emails []string) (map[string]moduleapi.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]moduleapi.User{}
	for _, e := range emails {
		if u, ok := m.byEmail[moduleapi.NormalizeEmail(e)]; ok {
			out[u.Email] = u
		}
	}
	return out, nil
}

// All implements moduleapi.Users.
func (m *MemUsers) All(context.Context) ([]moduleapi.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := slices.Collect(maps.Values(m.byEmail))
	slices.SortFunc(out, func(a, b moduleapi.User) int { return strings.Compare(a.Email, b.Email) })
	return out, nil
}

// ByIdentity implements moduleapi.Users.
func (m *MemUsers) ByIdentity(_ context.Context, kind, issuer, externalID string) (moduleapi.User, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	la, ok := m.accounts[accountKey(kind, issuer, externalID)]
	if !ok {
		return moduleapi.User{}, false, nil
	}
	for _, u := range m.byEmail {
		if u.ID == la.userID {
			return u, true, nil
		}
	}
	return moduleapi.User{}, false, nil
}

// Link implements moduleapi.Users.
func (m *MemUsers) Link(_ context.Context, userID string, acct moduleapi.Account) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := accountKey(acct.Kind, acct.Issuer, acct.ExternalID)
	if la, ok := m.accounts[key]; ok {
		if la.userID != userID {
			return moduleapi.ErrAccountTaken
		}
		m.accounts[key] = linkedAccount{userID, acct}
		return nil
	}
	for _, la := range m.accounts {
		if la.userID == userID && la.acct.Kind == acct.Kind && la.acct.Issuer == acct.Issuer {
			return moduleapi.ErrAccountKindLinked
		}
	}
	if m.accounts == nil {
		m.accounts = map[string]linkedAccount{}
	}
	m.accounts[key] = linkedAccount{userID, acct}
	return nil
}

// RedeemLinkCode implements moduleapi.Users.
func (m *MemUsers) RedeemLinkCode(ctx context.Context, code string, acct moduleapi.Account) (moduleapi.User, error) {
	m.mu.Lock()
	userID, ok := m.codes[code]
	delete(m.codes, code)
	m.mu.Unlock()
	if !ok {
		return moduleapi.User{}, moduleapi.ErrLinkCodeInvalid
	}
	if err := m.Link(ctx, userID, acct); err != nil {
		return moduleapi.User{}, err
	}
	people, err := m.ByID(ctx, []string{userID})
	return people[userID], err
}

func pad12(n int) string {
	s := strconv.Itoa(n)
	return strings.Repeat("0", 12-len(s)) + s
}

// dbUsers reads and writes the test database's core users table, as core does.
type dbUsers struct{ pool *pgxpool.Pool }

func (d dbUsers) Lookup(ctx context.Context, email string) (moduleapi.User, bool, error) {
	var u moduleapi.User
	err := d.pool.QueryRow(ctx, `SELECT id::text, email, display_name, handle FROM public.users WHERE email = $1`,
		moduleapi.NormalizeEmail(email)).Scan(&u.ID, &u.Email, &u.Name, &u.Handle)
	if errors.Is(err, pgx.ErrNoRows) {
		return moduleapi.User{}, false, nil
	}
	return u, err == nil, err
}

func (d dbUsers) Ensure(ctx context.Context, email, name string) (moduleapi.User, error) {
	email = moduleapi.NormalizeEmail(email)
	if email == "" {
		return moduleapi.User{}, errors.New("moduletest: Users.Ensure requires an email")
	}
	if strings.TrimSpace(name) == "" {
		name = email
	}
	var u moduleapi.User
	err := d.pool.QueryRow(ctx, `INSERT INTO public.users (email, display_name) VALUES ($1, $2)
		ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
		RETURNING id::text, email, display_name, handle`, email, name).Scan(&u.ID, &u.Email, &u.Name, &u.Handle)
	return u, err
}

func (d dbUsers) ByIdentity(ctx context.Context, kind, issuer, externalID string) (moduleapi.User, bool, error) {
	var u moduleapi.User
	err := d.pool.QueryRow(ctx, `SELECT u.id::text, u.email, u.display_name, u.handle
		FROM public.user_identities i JOIN public.users u ON u.id = i.user_id
		WHERE i.kind = $1 AND i.issuer = $2 AND i.external_id = $3`, kind, issuer, externalID).
		Scan(&u.ID, &u.Email, &u.Name, &u.Handle)
	if errors.Is(err, pgx.ErrNoRows) {
		return moduleapi.User{}, false, nil
	}
	return u, err == nil, err
}

func (d dbUsers) Link(ctx context.Context, userID string, acct moduleapi.Account) error {
	var owner string
	err := d.pool.QueryRow(ctx, `INSERT INTO public.user_identities (user_id, kind, issuer, external_id, label)
		VALUES ($1::uuid, $2, $3, $4, $5)
		ON CONFLICT (kind, issuer, external_id) DO UPDATE SET label = EXCLUDED.label
		WHERE user_identities.user_id = EXCLUDED.user_id
		RETURNING user_id::text`, userID, acct.Kind, acct.Issuer, acct.ExternalID, acct.Label).Scan(&owner)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return moduleapi.ErrAccountTaken
	case err != nil && strings.Contains(err.Error(), "user_identities_user_id_kind_issuer_key"):
		return moduleapi.ErrAccountKindLinked
	}
	return err
}

func (d dbUsers) RedeemLinkCode(ctx context.Context, code string, acct moduleapi.Account) (moduleapi.User, error) {
	var userID string
	err := d.pool.QueryRow(ctx, `DELETE FROM public.account_link_codes WHERE code_hash = $1 AND expires_at > now()
		RETURNING user_id::text`, linkCodeHash(code)).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return moduleapi.User{}, moduleapi.ErrLinkCodeInvalid
	}
	if err != nil {
		return moduleapi.User{}, err
	}
	if err := d.Link(ctx, userID, acct); err != nil {
		return moduleapi.User{}, err
	}
	people, err := d.ByID(ctx, []string{userID})
	return people[userID], err
}

func (d dbUsers) ByID(ctx context.Context, ids []string) (map[string]moduleapi.User, error) {
	rows, err := d.pool.Query(ctx, `SELECT id::text, email, display_name, handle FROM public.users
		WHERE id::text = ANY($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	people, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (moduleapi.User, error) {
		var u moduleapi.User
		return u, r.Scan(&u.ID, &u.Email, &u.Name, &u.Handle)
	})
	out := make(map[string]moduleapi.User, len(people))
	for _, u := range people {
		out[u.ID] = u
	}
	return out, err
}

func (d dbUsers) ByEmail(ctx context.Context, emails []string) (map[string]moduleapi.User, error) {
	normalized := make([]string, len(emails))
	for i, e := range emails {
		normalized[i] = moduleapi.NormalizeEmail(e)
	}
	rows, err := d.pool.Query(ctx, `SELECT id::text, email, display_name, handle FROM public.users
		WHERE email = ANY($1::text[])`, normalized)
	if err != nil {
		return nil, err
	}
	people, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (moduleapi.User, error) {
		var u moduleapi.User
		return u, r.Scan(&u.ID, &u.Email, &u.Name, &u.Handle)
	})
	out := make(map[string]moduleapi.User, len(people))
	for _, u := range people {
		out[u.Email] = u
	}
	return out, err
}

func (d dbUsers) All(ctx context.Context) ([]moduleapi.User, error) {
	rows, err := d.pool.Query(ctx, `SELECT id::text, email, display_name, handle, created_at FROM public.users ORDER BY email`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (moduleapi.User, error) {
		var u moduleapi.User
		return u, r.Scan(&u.ID, &u.Email, &u.Name, &u.Handle, &u.Created)
	})
}
