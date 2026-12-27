package authz

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// CoreModule is the module column of core's own permissions in the catalog.
const CoreModule = "core"

// CorePermissions are the permissions core declares, with the role that holds each today.
var CorePermissions = []moduleapi.PermissionRule{
	{Permission: moduleapi.CapSpawnVessel, Title: "Start chats and spawn vessels", DefaultRole: moduleapi.RoleMember},
	{Permission: moduleapi.CapLaunchWork, Title: "Launch approved work", DefaultRole: moduleapi.RoleMember},
	{Permission: moduleapi.CapAssign, Title: "Reassign work", DefaultRole: moduleapi.RoleMember},
	{Permission: moduleapi.CapApproveRun, Title: "Approve write runs", DefaultRole: moduleapi.RoleMember},
	{Permission: moduleapi.CapManageSharedCredentials, Title: "Manage the shared model key", DefaultRole: moduleapi.RoleAdmin},
	{Permission: moduleapi.PermManageMembers, Title: "See everyone's roles and manage members", DefaultRole: moduleapi.RoleAdmin},
	{Permission: moduleapi.PermManageSecrets, Title: "Manage the org's secrets", DefaultRole: moduleapi.RoleAdmin},
	{Permission: moduleapi.PermManageMaintenance, Title: "Switch maintenance and work through it", DefaultRole: moduleapi.RoleAdmin},
	{Permission: moduleapi.PermManageOrgPack, Title: "Publish the org pack and decide proposals to it", DefaultRole: moduleapi.RoleAdmin},
	{Permission: moduleapi.PermManageModuleSettings, Title: "Change a module's settings", DefaultRole: moduleapi.RoleAdmin, Scoped: true},
	{Permission: moduleapi.PermOpenAnyChat, Title: "Open, search and act on anyone's chats and inbox", DefaultRole: moduleapi.RoleAdmin},
}

// Entry is one permission in the catalog with the module that declares it.
type Entry struct {
	Permission  moduleapi.Permission `json:"permission"`
	Module      string               `json:"module"`
	Title       string               `json:"title"`
	DefaultRole moduleapi.Role       `json:"defaultRole"`
	Scoped      bool                 `json:"scoped"`
}

// Catalog is every permission core and the enabled modules declare; nothing else can be granted.
type Catalog struct {
	byName     map[moduleapi.Permission]Entry
	ordered    []Entry
	restricted Restricted
}

// BuildCatalog collects core's permissions and each manifest's (moduleapi.Manifest.PermissionRules),
// refusing a name declared twice.
func BuildCatalog(core []moduleapi.PermissionRule, mods []moduleapi.Manifest) (*Catalog, error) {
	c := &Catalog{byName: map[moduleapi.Permission]Entry{}}
	add := func(module string, rules []moduleapi.PermissionRule) error {
		for _, r := range rules {
			if prev, ok := c.byName[r.Permission]; ok {
				return fmt.Errorf("authz: permission %s is declared by %s and %s", r.Permission, prev.Module, module)
			}
			e := Entry{Permission: r.Permission, Module: module, Title: r.Title, DefaultRole: r.DefaultRole, Scoped: r.Scoped}
			c.byName[r.Permission] = e
			c.ordered = append(c.ordered, e)
		}
		return nil
	}
	if err := add(CoreModule, core); err != nil {
		return nil, err
	}
	for _, m := range mods {
		if err := add(m.ID, m.PermissionRules()); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(c.ordered[len(core):], func(a, b Entry) int {
		return cmp.Or(cmp.Compare(a.Module, b.Module), cmp.Compare(a.Permission, b.Permission))
	})
	return c, nil
}

// Lookup returns the entry for p; ok is false for a permission nobody declared.
func (c *Catalog) Lookup(p moduleapi.Permission) (Entry, bool) {
	if c == nil {
		return Entry{}, false
	}
	e, ok := c.byName[p]
	return e, ok
}

// Entries lists the catalog, core's first, then by module and permission.
func (c *Catalog) Entries() []Entry {
	if c == nil {
		return []Entry{}
	}
	return slices.Clone(c.ordered)
}
