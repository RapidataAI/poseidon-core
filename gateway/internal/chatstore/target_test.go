package chatstore

import (
	"strings"
	"testing"
)

func TestResolveChatTarget(t *testing.T) {
	cases := []struct {
		name        string
		source      string
		externalKey string
		hostVessel  string
		wantVessel  string
		wantKey     string
	}{
		{
			name:        "keyed chat resolves to its stored host + session key",
			source:      SourceDashboard,
			externalKey: "cht_deadbeef012345",
			hostVessel:  "session-abc123",
			wantVessel:  "session-abc123",
			wantKey:     "cht_deadbeef012345",
		},
		{
			name:        "keyed chat with no stored host is not addressable",
			source:      SourceDashboard,
			externalKey: "cht_deadbeef012345",
			hostVessel:  "",
			wantVessel:  "",
			wantKey:     "cht_deadbeef012345",
		},
		{
			name:        "plain chat resolves to its own vessel, no session key",
			source:      SourceDashboard,
			externalKey: "session-abc123",
			hostVessel:  "",
			wantVessel:  "session-abc123",
			wantKey:     "",
		},
		{
			name:        "external chat conversation is not directly addressable from the dashboard",
			source:      "chat_app",
			externalKey: "rooms/A|threads/B",
			wantVessel:  "",
			wantKey:     "",
		},
		{
			name:        "empty external key yields no target",
			source:      SourceDashboard,
			externalKey: "",
			wantVessel:  "",
			wantKey:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vessel, key := ResolveTarget(tc.source, tc.externalKey, tc.hostVessel)
			if vessel != tc.wantVessel || key != tc.wantKey {
				t.Fatalf("ResolveTarget(%q,%q,%q) = (%q,%q), want (%q,%q)",
					tc.source, tc.externalKey, tc.hostVessel, vessel, key, tc.wantVessel, tc.wantKey)
			}
		})
	}
}

func TestLabel(t *testing.T) {
	long := strings.Repeat("x", 200)
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain text", "Fix the deploy", "Fix the deploy"},
		{"first line only", "investigate this\nand that", "investigate this"},
		{"truncated + ellipsis", long, strings.Repeat("x", 80) + "…"},
		{"trims whitespace", "  spaced  ", "spaced"},
		{"empty when nothing", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Label(tc.in); got != tc.want {
				t.Fatalf("Label(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
