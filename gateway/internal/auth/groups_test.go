package auth

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

// The groups claim is read by name, else at a dotted path; an absent claim is not found (ask
// userinfo), a present claim of another shape is found with nil groups (refuse the login).
func TestClaimStrings(t *testing.T) {
	var claims map[string]any
	if err := json.Unmarshal([]byte(`{"groups":["eng","sales"],"mixed":["eng",7],"empty":[],"null_groups":null,"role":"admins","realm_access":{"roles":["ops"],"null_roles":null},"n":3,
		"https://example.com/groups":["ns"],"_claim_names":{"overage":"src1"}}`), &claims); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path  string
		want  []string
		found bool
	}{
		{"groups", []string{"eng", "sales"}, true},
		{"empty", []string{}, true},
		{"null_groups", nil, true},
		{"mixed", nil, true},
		{"role", []string{"admins"}, true},
		{"realm_access.roles", []string{"ops"}, true},
		{"realm_access.null_roles", nil, true},
		{"https://example.com/groups", []string{"ns"}, true},
		{"n", nil, true},
		{"realm_access", nil, true},
		{"missing", nil, false},
		{"groups.deeper", nil, false},
		{"overage", nil, true},
	} {
		got, found := claimStrings(claims, tc.path)
		if !slices.Equal(got, tc.want) || (got == nil) != (tc.want == nil) || found != tc.found {
			t.Errorf("claimStrings(%q) = %#v, %v; want %#v, %v", tc.path, got, found, tc.want, tc.found)
		}
	}
}

// Unreadable groups (nil) refuse the login without touching roles; read groups, empty ones
// included, are synced, and the sync's own error refuses too.
func TestSyncRoles(t *testing.T) {
	for _, tc := range []struct {
		name    string
		groups  []string
		syncErr error
		synced  bool
		wantErr bool
	}{
		{"unreadable claim", nil, nil, false, true},
		{"no groups", []string{}, nil, true, false},
		{"groups", []string{"eng"}, nil, true, false},
		{"sync fails", []string{"eng"}, errors.New("db down"), true, true},
	} {
		var synced bool
		h := &Handler{}
		h.SetRoleSync(func(context.Context, *User, []string) error { synced = true; return tc.syncErr })
		err := h.syncRoles(context.Background(), &User{Email: "a@example.com"}, tc.groups)
		if synced != tc.synced || (err != nil) != tc.wantErr {
			t.Errorf("%s: synced %v, err %v", tc.name, synced, err)
		}
	}
}
