package server

import (
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
)

// The admins every policy holds: Helm's list, plus the quickstart's local sign-in.
func TestAdminsOf(t *testing.T) {
	for _, tc := range []struct {
		name   string
		admins []string
		local  *auth.LocalConfig
		want   []string
	}{
		{"none", nil, nil, nil},
		{"listed in Helm", []string{"a@example.com", "b@example.com"}, nil, []string{"a@example.com", "b@example.com"}},
		{"quickstart local sign-in is admin", nil, &auth.LocalConfig{Email: "admin@poseidon.local"}, []string{"admin@poseidon.local"}},
		{"local sign-in beside Helm's list", []string{"a@example.com"}, &auth.LocalConfig{Email: "admin@poseidon.local"},
			[]string{"a@example.com", "admin@poseidon.local"}},
	} {
		got := adminsOf(tc.admins, tc.local)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: adminsOf = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A gateway with no auth configured starts only on an explicit POSEIDON_AUTH_DISABLED=true.
func TestRequireAuthOptOut(t *testing.T) {
	for raw, wantErr := range map[string]bool{"": true, "false": true, "1": true, "yes": true, "true": false, " true ": false} {
		if err := requireAuthOptOut(raw); (err != nil) != wantErr {
			t.Errorf("requireAuthOptOut(%q) = %v, want error %v", raw, err, wantErr)
		}
	}
}
