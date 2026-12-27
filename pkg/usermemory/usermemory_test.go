package usermemory

import "testing"

func TestValidPath(t *testing.T) {
	for p, want := range map[string]bool{
		"MEMORY.md":           true,
		"user_role.md":        true,
		"topics/deploy.md":    true,
		"":                    false,
		"/etc/passwd.md":      false,
		"../escape.md":        false,
		"a/../b.md":           false,
		"./MEMORY.md":         false,
		".hidden.md":          false,
		"dir/.hidden/x.md":    false,
		"notes.txt":           false,
		"MEMORY.md.partial":   false,
		"win\\path.md":        false,
		"double//slash.md":    false,
		"trailing/":           false,
		"nul\x00.md":          false,
		"dir/sub/deep/one.md": true,
	} {
		if got := ValidPath(p); got != want {
			t.Errorf("ValidPath(%q) = %v, want %v", p, got, want)
		}
	}
}
