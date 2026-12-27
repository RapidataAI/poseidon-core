package authz

import (
	"reflect"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestBuildCatalog(t *testing.T) {
	core := []moduleapi.PermissionRule{{Permission: "core.spawn-vessel", Title: "Spawn", DefaultRole: moduleapi.RoleMember}}
	notes := moduleapi.Manifest{ID: "notes", Title: "Notes",
		Access:       moduleapi.Access{View: moduleapi.RoleMember},
		Permissions:  []moduleapi.PermissionRule{{Permission: "notes.export", Title: "Export", DefaultRole: moduleapi.RoleAdmin, Scoped: true}},
		Capabilities: []moduleapi.CapabilityRule{{Capability: "notes.audit", MinRole: moduleapi.RoleMember}},
	}
	alpha := moduleapi.Manifest{ID: "alpha", Title: "Alpha"}
	for name, tc := range map[string]struct {
		core []moduleapi.PermissionRule
		mods []moduleapi.Manifest
		want []Entry
	}{
		"core first, then modules with their implicit view and legacy capabilities": {
			core: core, mods: []moduleapi.Manifest{notes, alpha},
			want: []Entry{
				{Permission: "core.spawn-vessel", Module: "core", Title: "Spawn", DefaultRole: moduleapi.RoleMember},
				{Permission: "alpha.view", Module: "alpha", Title: "Open Alpha", DefaultRole: moduleapi.RoleViewer},
				{Permission: "notes.audit", Module: "notes", Title: "notes.audit", DefaultRole: moduleapi.RoleMember},
				{Permission: "notes.export", Module: "notes", Title: "Export", DefaultRole: moduleapi.RoleAdmin, Scoped: true},
				{Permission: "notes.view", Module: "notes", Title: "Open Notes", DefaultRole: moduleapi.RoleMember},
			},
		},
		"a module declared twice is refused": {core: core, mods: []moduleapi.Manifest{alpha, alpha}},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := BuildCatalog(tc.core, tc.mods)
			if tc.want == nil {
				if err == nil {
					t.Fatal("want an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Entries(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("entries = %+v\nwant %+v", got, tc.want)
			}
			if _, ok := c.Lookup("notes.unknown"); ok {
				t.Error("an undeclared permission is in the catalog")
			}
		})
	}
}
