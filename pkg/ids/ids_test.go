package ids

import (
	"testing"
	"time"
)

func TestIDs(t *testing.T) {
	at := time.Date(2026, 10, 28, 9, 48, 52, 630e6, time.UTC)
	cases := []struct {
		name     string
		id       string
		chat     bool
		vessel   bool
		wantTime time.Time
	}{
		{"a job id decodes like the C# generator", "job_1ZGq8iETzEK8d5", false, false, at},
		{"minted chat", NewChat(at), true, false, at},
		{"minted vessel", NewVessel(at), false, true, at},
		{"chat id cut short", "cht_1ZGhMK", false, false, time.Time{}},
		{"vessel name with an upper-case character", "ves-14xqrphcY6n3wd", false, false, time.Time{}},
		{"old vessel name", "session-8b585e8d", false, false, time.Time{}},
		{"uuid", "3f6c0a9e-1b2d-4c7e-9a41-0d2e6b7c8f90", false, false, time.Time{}},
	}
	for in, want := range map[string]string{
		"cht_1ZGhMK8Ky9Pf34":                     "cht_1ZGhMK8Ky9Pf34",
		" 3F6C0A9E-1B2D-4C7E-9A41-0D2E6B7C8F90 ": "3f6c0a9e-1b2d-4c7e-9a41-0d2e6b7c8f90",
		"session-8b585e8d":                       "",
	} {
		if got, ok := ParseChat(in); got != want || ok != (want != "") {
			t.Errorf("ParseChat(%q) = %q, %v", in, got, ok)
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := IsChat(c.id); got != c.chat {
				t.Errorf("IsChat(%q) = %v", c.id, got)
			}
			if got := IsVessel(c.id); got != c.vessel {
				t.Errorf("IsVessel(%q) = %v", c.id, got)
			}
			got, ok := Time(c.id)
			if ok != !c.wantTime.IsZero() || !got.Equal(c.wantTime) {
				t.Errorf("Time(%q) = %v, %v; want %v", c.id, got, ok, c.wantTime)
			}
		})
	}
}
