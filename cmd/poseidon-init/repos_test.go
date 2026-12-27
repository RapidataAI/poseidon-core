package main

import "testing"

func TestResolveRepo(t *testing.T) {
	for _, tc := range []struct {
		raw, host, org, url, name string
		bad                       bool
	}{
		{raw: "https://github.com/acme/design-system.git", url: "https://github.com/acme/design-system.git", name: "design-system"},
		{raw: "https://github.com/acme/ops", url: "https://github.com/acme/ops", name: "ops"},
		{raw: "git@github.com:acme/poseidon.git", url: "git@github.com:acme/poseidon.git", name: "poseidon"},
		{raw: "acme/infrastructure", url: "https://github.com/acme/infrastructure.git", name: "infrastructure"},
		{raw: "example-web", org: "acme", url: "https://github.com/acme/example-web.git", name: "example-web"},
		{raw: "acme/api", host: "github.corp.internal", url: "https://github.corp.internal/acme/api.git", name: "api"},
		{raw: "api", host: "github.corp.internal", org: "acme", url: "https://github.corp.internal/acme/api.git", name: "api"},
		{raw: "acme/platform/api", host: "gitlab.example.com", url: "https://gitlab.example.com/acme/platform/api.git", name: "api"},
		{raw: "acme/platform/sub/service.git", host: "gitlab.example.com", url: "https://gitlab.example.com/acme/platform/sub/service.git", name: "service"},
		{raw: "api", host: "gitlab.example.com", org: "acme/platform", url: "https://gitlab.example.com/acme/platform/api.git", name: "api"},
		{raw: "a/b/c", url: "https://github.com/a/b/c.git", name: "c"},
		{raw: "example-web", bad: true},
		{raw: "", bad: true},
		{raw: "--upload-pack=x", bad: true},
		{raw: "file:///etc/passwd", bad: true},
		{raw: "ext::sh -c id", bad: true},
		{raw: "..", org: "acme", bad: true},
		{raw: "acme/../evil", bad: true},
		{raw: "acme/./repo", bad: true},
		{raw: "acme//repo", bad: true},
		{raw: "/acme/repo", bad: true},
		{raw: "acme/repo/", bad: true},
		{raw: "acme/repo", host: "bad host", bad: true},
		{raw: "api", org: "acme/..", bad: true},
	} {
		url, name, err := resolveRepo(tc.raw, tc.host, tc.org)
		if tc.bad {
			if err == nil {
				t.Errorf("resolveRepo(%q, %q, %q) = %q, %q; want an error", tc.raw, tc.host, tc.org, url, name)
			}
			continue
		}
		if err != nil || url != tc.url || name != tc.name {
			t.Errorf("resolveRepo(%q, %q, %q) = %q, %q, %v; want %q, %q", tc.raw, tc.host, tc.org, url, name, err, tc.url, tc.name)
		}
	}
}
