package accessaudit

import "testing"

func TestUser(t *testing.T) {
	for in, want := range map[string]string{"Riley@Example.com": "riley@example.com", " RILEY ": "riley", "": ""} {
		if got := User(in); got != want {
			t.Errorf("User(%q) = %q, want %q", in, got, want)
		}
	}
}
