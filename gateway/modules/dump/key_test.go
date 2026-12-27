package dump

import "testing"

func TestObjectKey(t *testing.T) {
	cases := []struct {
		email, path, want string
	}{
		{"riley@example.com", "reports/out.csv", "riley@example.com/reports/out.csv"},
		{"  Riley@Example.com ", "index.html", "riley@example.com/index.html"},
		{"riley@example.com", "/leading/slash.txt", "riley@example.com/leading/slash.txt"},
		{"riley@example.com", "a//b///c.txt", "riley@example.com/a/b/c.txt"},
		{"riley@example.com", "site/", "riley@example.com/site/index.html"},
		{"riley@example.com", "./x", "riley@example.com/x"},
		// traversal must stay inside the owner's prefix
		{"riley@example.com", "../someone-else/secret", "riley@example.com/someone-else/secret"},
		{"riley@example.com", "../../etc/passwd", "riley@example.com/etc/passwd"},
		{"riley@example.com", "a/../../../b.txt", "riley@example.com/b.txt"},
		{"riley@example.com", "..", ""},
		{"riley@example.com", "../..", ""},
		// empties
		{"riley@example.com", "", ""},
		{"riley@example.com", "   ", ""},
		{"riley@example.com", "/", "riley@example.com/index.html"},
		{"", "a.txt", ""},
		// reserved segments, and handles that only look like them
		{"_staged", "a.txt", ""},
		{"_share", "a.txt", ""},
		{"_ops@example.com", "a.txt", "_ops@example.com/a.txt"},
		{"usr-0f3a9c2e1b7d4a60", "a.txt", "usr-0f3a9c2e1b7d4a60/a.txt"},
	}
	for _, c := range cases {
		if got := ObjectKey(c.email, c.path); got != c.want {
			t.Errorf("ObjectKey(%q, %q) = %q, want %q", c.email, c.path, got, c.want)
		}
	}
}
