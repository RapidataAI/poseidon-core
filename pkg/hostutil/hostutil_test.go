package hostutil

import "testing"

func TestVesselNameFromHost(t *testing.T) {
	const base = "poseidon.example.internal"
	cases := []struct {
		host string
		base string
		want string
		// session: the host names a vessel under base (SessionVessel's ok).
		session bool
		site    string
	}{
		// Plain session hosts (historical behavior).
		{"session-abc1def2.poseidon.example.internal", base, "session-abc1def2", true, "session-abc1def2"},
		{"cli-riley-x7k2.poseidon.example.internal", base, "cli-riley-x7k2", true, "cli-riley-x7k2"},
		// Port-exposure hosts — one nested label.
		{"api.session-abc1def2.poseidon.example.internal", base, "session-abc1def2", true, "api.session-abc1def2"},
		{"app.session-abc1def2.poseidon.example.internal", base, "session-abc1def2", true, "app.session-abc1def2"},
		{"web.cli-riley-x7k2.poseidon.example.internal", base, "cli-riley-x7k2", true, "web.cli-riley-x7k2"},
		// Host header with port, case, trailing dot.
		{"api.session-abc.poseidon.example.internal:443", base, "session-abc", true, "api.session-abc"},
		{"API.SESSION-ABC.POSEIDON.EXAMPLE.INTERNAL", base, "session-abc", true, "api.session-abc"},
		{"session-abc.poseidon.example.internal.", base, "session-abc", true, "session-abc"},
		// Dot-prefixed base domain (cookie-domain form).
		{"api.session-abc.poseidon.example.internal", "." + base, "session-abc", true, "api.session-abc"},
		// No base domain configured → first-label fallback.
		{"session-abc.poseidon.example.internal", "", "session-abc", false, ""},
		// Host outside the base domain → first-label fallback.
		{"poseidon.example.org", base, "poseidon", false, ""},
		// The bare base domain itself → fallback (no vessel label).
		{"poseidon.example.internal", base, "poseidon", false, ""},
	}
	for _, c := range cases {
		if _, ok := SessionVessel(c.host, c.base); ok != c.session {
			t.Errorf("SessionVessel(%q, %q) ok = %v, want %v", c.host, c.base, ok, c.session)
		}
		if site, _ := SessionSite(c.host, c.base); site != c.site {
			t.Errorf("SessionSite(%q, %q) = %q, want %q", c.host, c.base, site, c.site)
		}
		if got := VesselNameFromHost(c.host, c.base); got != c.want {
			t.Errorf("VesselNameFromHost(%q, %q) = %q, want %q", c.host, c.base, got, c.want)
		}
	}
}

func TestHostname(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"https://Poseidon.Example.com:8443/path", "Poseidon.Example.com"},
		{"http://localhost:3000", "localhost"},
		{"example.com:443", "example.com"},
		{"[2001:db8::1]:8080", "2001:db8::1"},
		{"bare-host", "bare-host"},
	}
	for _, c := range cases {
		if got := Hostname(c.raw); got != c.want {
			t.Errorf("Hostname(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestSessionScheme(t *testing.T) {
	for _, c := range []struct {
		raw, base, want string
	}{
		{"", "poseidon.example.com", "https"},
		{"http", "poseidon.localhost", "http"},
		{"http", "localhost", "http"},
		{"http", "poseidon.localhost.example.com", ""},
		{"http", "", ""},
		{"ftp", "poseidon.localhost", ""},
	} {
		got, err := SessionScheme(c.raw, c.base)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("SessionScheme(%q, %q) = %q, %v; want %q", c.raw, c.base, got, err, c.want)
		}
	}
}
