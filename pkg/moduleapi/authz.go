package moduleapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Permission is an action core's role policy may refuse a person, named "<module id>.<name>"
// ("core.<name>" for core's own). An unknown one is always refused.
type Permission string

// Capability is the earlier name of Permission, kept until every module says Permission.
type Capability = Permission

// The permissions core declares itself. CapLaunchWork turns an approved proposal (a decomposition,
// a design doc) into running vessels.
const (
	CapSpawnVessel             Permission = "core.spawn-vessel"
	CapLaunchWork              Permission = "core.launch-work"
	CapAssign                  Permission = "core.assign"
	CapApproveRun              Permission = "core.approve-run"
	CapManageSharedCredentials Permission = "core.manage-shared-credentials"
	PermManageMembers          Permission = "core.manage-members"
	PermManageSecrets          Permission = "core.manage-secrets"
	PermManageMaintenance      Permission = "core.manage-maintenance"
	PermManageOrgPack          Permission = "core.manage-org-pack"
	PermManageModuleSettings   Permission = "core.manage-module-settings"
	PermOpenAnyChat            Permission = "core.open-any-chat"
)

// ViewPermission is the name of the permission every module gets without declaring it ("<id>.view").
const ViewPermission = "view"

// Role is a built-in platform role, ranked viewer < member < admin.
type Role string

// The roles core ranks.
const (
	RoleViewer Role = "viewer"
	RoleMember Role = "member"
	RoleAdmin  Role = "admin"
)

var roleRank = map[Role]int{RoleViewer: 1, RoleMember: 2, RoleAdmin: 3}

// Valid reports whether r is one of the ranked roles.
func (r Role) Valid() bool { return roleRank[r] > 0 }

// Roles are the ranked roles a person holds once core resolved them: those role bindings give them, and admin
// when the deployment lists them.
type Roles []Role

// Has reports whether r is among the roles.
func (rs Roles) Has(r Role) bool { return slices.Contains(rs, r) }

// Highest returns the highest-ranked role in rs, or "" when none is valid.
func (rs Roles) Highest() Role {
	var best Role
	for _, r := range rs {
		if roleRank[r] > roleRank[best] {
			best = r
		}
	}
	return best
}

// AtLeast reports whether the highest role reaches min; an unranked min is never reached.
func (rs Roles) AtLeast(min Role) bool {
	if !min.Valid() {
		return false
	}
	best := 0
	for _, r := range rs {
		best = max(best, roleRank[r])
	}
	return best >= roleRank[min]
}

// PermissionRule declares one permission: its name, what the catalog calls it and the lowest built-in
// role that holds it. Scoped permissions are checked on a resource name the module defines (CanOn).
type PermissionRule struct {
	Permission  Permission
	Title       string
	DefaultRole Role
	Scoped      bool
}

func (r PermissionRule) validate(module string) error {
	name, ok := strings.CutPrefix(string(r.Permission), module+".")
	if !ok || !verbPattern.MatchString(name) {
		return fmt.Errorf("permission %q: want %s.<lower-case-name>", r.Permission, module)
	}
	if name == ViewPermission {
		return fmt.Errorf("permission %s is implicit; set Access.View for its default role", r.Permission)
	}
	if strings.TrimSpace(r.Title) == "" {
		return fmt.Errorf("permission %s: needs a title", r.Permission)
	}
	if !r.DefaultRole.Valid() {
		return fmt.Errorf("permission %s: needs a DefaultRole of viewer, member or admin", r.Permission)
	}
	return nil
}

// Access says who reaches a module's dashboard: the default role of its implicit "<id>.view", and the
// routes that need another of its permissions.
type Access struct {
	// View is the default role of "<id>.view"; "" is viewer.
	View Role
	// Routes maps a dashboard, page or agent ServeMux pattern to the permission it needs instead of "<id>.view".
	Routes map[string]Permission
}

// CapabilityRule is a capability a module adds to core's policy (Manifest.Capabilities).
// Its name starts with "<module id>."; an admin always holds it. Manifest.Permissions replaces it.
type CapabilityRule struct {
	Capability Capability
	// MinRole is the lowest role that holds it; ignored when Allow is set.
	MinRole Role
	// Allow decides from the person's resolved roles instead of MinRole.
	Allow func(Roles) bool
}

func (r CapabilityRule) validate(module string) error {
	name, ok := strings.CutPrefix(string(r.Capability), module+".")
	if !ok || !verbPattern.MatchString(strings.ReplaceAll(name, "_", "-")) {
		return fmt.Errorf("capability %q: want %s.<lower-case name>", r.Capability, module)
	}
	if r.Allow == nil && !r.MinRole.Valid() {
		return fmt.Errorf("capability %s: needs a MinRole of viewer, member or admin, or an Allow", r.Capability)
	}
	return nil
}

// Authz is core's role policy (roles from role bindings and the deployment's admin list), the one a module
// checks before acting for a person. Core checks it for a module's routes, actions and overlays (RequirePermission).
type Authz interface {
	// Can fails closed: an unknown permission or a failed role lookup is refused, and so is a caller
	// with no user id unless the gateway runs without sign-in.
	Can(ctx context.Context, userID string, p Permission) bool
	// CanOn is Can for a scoped permission on one resource the module names.
	CanOn(ctx context.Context, userID string, p Permission, resource string) bool
	// Resources lists the resources userID holds p on; all is true when no rule narrows it.
	Resources(ctx context.Context, userID string, p Permission) (names []string, all bool)
	// Paused is nil, or an error wrapping ErrMaintenance whose text is what the person is told,
	// while maintenance keeps everyone but admins from starting or continuing work.
	Paused(ctx context.Context, userID string) error
}

// ErrMaintenance is Poseidon refusing a non-admin's work while maintenance is on.
var ErrMaintenance = errors.New("poseidon is in maintenance")

// Users reads and creates core's users rows, which a module's person columns may
// reference by foreign key.
type Users interface {
	// Lookup returns the person whose contact email is email; ok is false when there is none.
	// An email finds someone to name or notify, never who is calling.
	Lookup(ctx context.Context, email string) (u User, ok bool, err error)
	// Ensure returns the person with email, creating them named name ("" = the email)
	// when missing, for a module row whose foreign key names someone who never signed in.
	// An existing person keeps their name.
	Ensure(ctx context.Context, email, name string) (User, error)
	// ByID returns the people with ids, keyed by id, with their email as stored; an unknown or
	// malformed id is absent. It resolves a module row's foreign key to users.
	ByID(ctx context.Context, ids []string) (map[string]User, error)
	// ByEmail returns the people with emails in one read, keyed by normalized email; an
	// unknown one is absent.
	ByEmail(ctx context.Context, emails []string) (map[string]User, error)
	// All returns every person, with Created set: those who signed in and those Ensure created.
	All(ctx context.Context) ([]User, error)
	// ByIdentity is the person who linked account (kind, issuer, externalID); an email is never one.
	ByIdentity(ctx context.Context, kind, issuer, externalID string) (u User, ok bool, err error)
	// Link records that userID proved acct is theirs, on a request they are signed in to; ErrAccountTaken
	// when another person holds it, ErrAccountKindLinked when they already linked another of its kind.
	Link(ctx context.Context, userID string, acct Account) error
	// RedeemLinkCode links acct, which sent code from the channel, to the person who drew code in
	// Settings; the code is spent either way. ErrLinkCodeInvalid for an unknown or expired code.
	RedeemLinkCode(ctx context.Context, code string, acct Account) (User, error)
}

// Account is one account a person proved is theirs: Kind names the platform ("oidc", a module's
// own kind), Issuer its instance (issuer URL, host, workspace), ExternalID its immutable id there.
type Account struct {
	Kind, Issuer, ExternalID string
	// Label is what the person recognizes the account by (a login, a display name); never matched on.
	Label    string
	LinkedAt time.Time
}

var (
	// ErrAccountTaken is an account another person already linked.
	ErrAccountTaken = errors.New("moduleapi: account is linked to another person")
	// ErrAccountKindLinked is a second account of a kind and issuer the person already linked.
	ErrAccountKindLinked = errors.New("moduleapi: person already linked an account of this kind")
	// ErrLinkCodeInvalid is a link code nobody drew, one already spent, or one past its expiry.
	ErrLinkCodeInvalid = errors.New("moduleapi: link code is invalid or expired")
)

// User is one core users row. ID is the person, the only key a module's per-person rows use; Email is
// a normalized contact address that can change hands; Handle is the immutable slug in their URLs and
// storage names. Created, when core made the row (a first sign-in or an Ensure), is set by All only.
type User struct {
	ID      string
	Email   string
	Name    string
	Handle  string
	Created time.Time
}

// NormalizeEmail is s trimmed and lower-cased, "" unless it is printable ASCII without spaces or path
// separators: Unicode case folding would make two addresses one.
func NormalizeEmail(s string) string {
	s = strings.TrimSpace(s)
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f || c == '/' || c == '\\' {
			return ""
		}
	}
	if strings.Count(s, "@") != 1 || strings.Contains(s, "..") {
		return ""
	}
	return strings.ToLower(s)
}

// WritePermissionDenied refuses a request that needs p: 403 permission_denied naming it.
func WritePermissionDenied(w http.ResponseWriter, p Permission) {
	WriteError(w, http.StatusForbidden, "permission_denied", "you need the "+string(p)+" permission")
}

// Permissioned reports whether a surface's routes need a permission; sidecar, public and webhook routes gate
// themselves.
func (s Surface) Permissioned() bool {
	return s == SurfaceDashboard || s == SurfacePage || s == SurfaceAgent
}

// RequirePermission wraps a route's handler so it refuses a person without the permission Access.Routes names
// for pattern, else "<id>.view"; on the agent surface that person is the vessel's owner. The hosts call it for
// every route.
func (m Manifest) RequirePermission(s Surface, pattern string, a Authz, h http.Handler) http.Handler {
	if !s.Permissioned() {
		return h
	}
	perm, ok := m.Access.Routes[pattern]
	if !ok {
		perm = m.ViewPermission()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, _ := ViewerFromContext(r.Context())
		who := v.UserID
		if s == SurfaceAgent {
			who = v.VesselOwnerID
		}
		if a == nil || !a.Can(r.Context(), who, perm) {
			WritePermissionDenied(w, perm)
			return
		}
		h.ServeHTTP(w, r)
	})
}
