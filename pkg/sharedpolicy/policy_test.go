package sharedpolicy

import (
	"errors"
	"fmt"
	"testing"
)

// testCatalog is core's settings plus three a module keeps under bare keys.
var testCatalog = append(CoreCapabilities(),
	Capability{Key: "write-runs", Title: "Write runs", Ceiling: true, Default: true},
	Capability{Key: "splits", Title: "Splits", Ceiling: true, Default: true},
	Capability{Key: "message", Title: "Messages", Ceiling: true})

// orgWith is an OrgConfig over testCatalog with the given ceiling and defaults.
func orgWith(ceiling, defaults map[string]bool) OrgConfig {
	c := DefaultOrgConfig(testCatalog)
	c.Ceiling, c.Defaults = ceiling, defaults
	return c
}

func TestParseOrgConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		raw     string
		wantErr error
		check   func(t *testing.T, cfg OrgConfig)
	}{
		{"empty uses defaults", "", nil, func(t *testing.T, cfg OrgConfig) {
			if !cfg.CeilingAllows(CapOrgRepoPR) || !cfg.CeilingAllows("mcp:gmail") || cfg.CeilingAllows(CapPersonalSecrets) {
				t.Fatalf("ceiling = %+v", cfg.Ceiling)
			}
			if !cfg.Defaults[CapOrgRepoPR] || !cfg.Defaults["write-runs"] || !cfg.Defaults["splits"] || cfg.Defaults["message"] {
				t.Fatalf("defaults = %+v", cfg.Defaults)
			}
		}},
		{"explicit mcp override beats wildcard", `{"ceiling":{"org-repo-pr":true,"mcp:*":true,"mcp:gmail":false},"defaults":{"org-repo-pr":true,"mcp:gdocs":true}}`, nil, func(t *testing.T, cfg OrgConfig) {
			if cfg.CeilingAllows("mcp:gmail") || !cfg.CeilingAllows("mcp:gdocs") {
				t.Fatalf("unexpected mcp ceiling: %+v", cfg.Ceiling)
			}
		}},
		{"narrow ceiling clamps omitted defaults", `{"ceiling":{"org-repo-pr":true}}`, nil, func(t *testing.T, cfg OrgConfig) {
			if !cfg.Defaults[CapOrgRepoPR] || cfg.Defaults["write-runs"] || cfg.Defaults["splits"] {
				t.Fatalf("defaults = %+v", cfg.Defaults)
			}
		}},
		{"empty ceiling denies all", `{"ceiling":{}}`, nil, func(t *testing.T, cfg OrgConfig) {
			if cfg.CeilingAllows(CapOrgRepoPR) || cfg.CeilingAllows("mcp:gmail") || len(cfg.Defaults) != 0 {
				t.Fatalf("cfg = %+v", cfg)
			}
		}},
		{"explicit empty defaults stays empty", `{"ceiling":{"message":true},"defaults":{}}`, nil, func(t *testing.T, cfg OrgConfig) {
			if !cfg.CeilingAllows("message") || cfg.Defaults["message"] || cfg.Defaults[CapOrgRepoPR] {
				t.Fatalf("cfg = %+v", cfg)
			}
		}},
		{"defaults exceeding ceiling fails", `{"ceiling":{"org-repo-pr":false},"defaults":{"org-repo-pr":true}}`, ErrAboveCeiling, nil},
		{"wildcard in defaults fails", `{"ceiling":{"mcp:*":true},"defaults":{"mcp:*":true}}`, ErrInvalidKey, nil},
		{"reserved mcp changes fails", `{"ceiling":{"mcp:Changes":true},"defaults":{}}`, ErrInvalidKey, nil},
		{"unknown key fails", `{"ceiling":{"bogus":true},"defaults":{}}`, ErrInvalidKey, nil},
		{"unknown module key passes by form", `{"ceiling":{"module:gone.x":true}}`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := ParseOrgConfig(tc.raw, testCatalog)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if tc.check != nil {
				tc.check(t, cfg)
			}
		})
	}
}

func TestResolveAndFailClosed(t *testing.T) {
	t.Parallel()
	for _, p := range []*Policy{nil, {}} {
		if p.Resolved() || !p.Shared() || p.Allowed(CapOrgRepoPR) {
			t.Fatalf("unresolved policy must fail closed: %+v", p)
		}
	}
	if !Private().Resolved() || Private().Shared() || !Private().Allowed("mcp:gmail") {
		t.Fatal("Private() should allow everything")
	}
	if !DenyAll().Resolved() || !DenyAll().Shared() || DenyAll().Allowed(CapOrgRepoPR) {
		t.Fatal("DenyAll() should deny everything")
	}
	cfg := orgWith(
		map[string]bool{CapOrgRepoPR: true, "message": true, CapPersonalSecrets: false, MCPWildcard: true, "mcp:gmail": false},
		map[string]bool{CapOrgRepoPR: true, "message": false})
	p := cfg.Resolve(
		map[string]bool{"mcp:slack": true, CapPersonalSecrets: true, "mcp:gmail": true},
		map[string]bool{"message": true, CapOrgRepoPR: false},
	)
	for k, want := range map[string]bool{CapOrgRepoPR: false, "message": true, "mcp:slack": true, "mcp:gmail": false, CapPersonalSecrets: false} {
		if got := p.Allowed(k); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", k, got, want)
		}
	}
}

func TestDecodeStoredOverrides(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		raw     string
		wantErr bool
		wantLen int
	}{
		{"empty", "", false, 0},
		{"sql null", "null", false, 0},
		{"valid sparse", `{"message":true,"mcp:My_Server-1":false}`, false, 2},
		{"null value rejected", `{"message":null}`, true, 0},
		{"string value rejected", `{"message":"true"}`, true, 0},
		{"wildcard rejected", `{"mcp:*":true}`, true, 0},
		{"reserved changes rejected", `{"mcp:changes":true}`, true, 0},
		{"overlong mcp id rejected", `{"mcp:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa":true}`, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := DecodeStoredOverrides([]byte(tc.raw))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if !tc.wantErr && len(got) != tc.wantLen {
				t.Fatalf("len = %d, want %d", len(got), tc.wantLen)
			}
		})
	}
}

func TestApplyPatchAndMaps(t *testing.T) {
	t.Parallel()
	bPtr := func(v bool) *bool { return &v }
	org := orgWith(map[string]bool{CapOrgRepoPR: true, "message": true, MCPWildcard: true, "mcp:blocked": false},
		map[string]bool{CapOrgRepoPR: true})
	if _, err := org.ApplyPatch(nil, map[string]*bool{"nope": bPtr(true)}); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("unknown key err = %v, want ErrInvalidKey", err)
	}
	if _, err := org.ApplyPatch(nil, map[string]*bool{MCPWildcard: bPtr(true)}); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("wildcard err = %v, want ErrInvalidKey", err)
	}
	if _, err := org.ApplyPatch(nil, map[string]*bool{"mcp:changes": bPtr(true)}); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("reserved mcp:changes err = %v, want ErrInvalidKey", err)
	}
	if _, err := org.ApplyPatch(nil, map[string]*bool{CapPersonalSecrets: bPtr(true)}); !errors.Is(err, ErrAboveCeiling) {
		t.Fatalf("above ceiling err = %v, want ErrAboveCeiling", err)
	}
	if _, err := org.ApplyPatch(nil, map[string]*bool{"mcp:blocked": bPtr(true)}); !errors.Is(err, ErrAboveCeiling) {
		t.Fatalf("blocked mcp err = %v, want ErrAboveCeiling", err)
	}
	// Setting false or deleting an above-ceiling key is allowed.
	next, err := org.ApplyPatch(map[string]bool{"message": true}, map[string]*bool{
		"message": nil, "mcp:gdrive": bPtr(true), CapPersonalSecrets: bPtr(false),
	})
	if err != nil {
		t.Fatalf("ApplyPatch valid: %v", err)
	}
	if _, ok := next["message"]; ok || !next["mcp:gdrive"] || next[CapPersonalSecrets] {
		t.Fatalf("unexpected next = %v", next)
	}
	// Clearing all keys returns nil so SQL stores NULL.
	cleared, err := org.ApplyPatch(next, map[string]*bool{"mcp:gdrive": nil, CapPersonalSecrets: nil})
	if err != nil || cleared != nil {
		t.Fatalf("cleared = %v, err = %v; want nil, nil", cleared, err)
	}
	huge := make(map[string]bool, maxStoredOverrides)
	for i := range maxStoredOverrides {
		huge[fmt.Sprintf("mcp:s%d", i)] = true
	}
	if _, err := org.ApplyPatch(huge, map[string]*bool{"mcp:extra": bPtr(true)}); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("over-cap err = %v, want ErrInvalidKey", err)
	}

	mcps := []string{"gdrive", "blocked"}
	ceil := org.CeilingMap(mcps, nil)
	if !ceil["mcp:gdrive"] || ceil["mcp:blocked"] || ceil[CapPersonalSecrets] {
		t.Fatalf("CeilingMap = %v", ceil)
	}
	defs := org.DefaultsMap(mcps, nil)
	if !defs[CapOrgRepoPR] || defs["message"] {
		t.Fatalf("DefaultsMap = %v", defs)
	}
	eff := org.EffectiveMap(map[string]bool{"message": true}, map[string]bool{"mcp:gdrive": true}, mcps, nil)
	if !eff[CapOrgRepoPR] || !eff["message"] || !eff["mcp:gdrive"] || eff["mcp:blocked"] {
		t.Fatalf("EffectiveMap = %v", eff)
	}
}

// A module's capability is off by default, within the default ceiling, and decodes even when no module declares it.
func TestModuleCapabilities(t *testing.T) {
	org := DefaultOrgConfig(testCatalog)
	key := ModuleKey("alpha", "publish")
	if !ValidKey(key, false) || ValidKey("module:Alpha.publish", false) || ValidKey("module:alpha", false) ||
		ValidKey("module:alpha.publish-", false) || ValidKey("module:a--b.x", false) ||
		ValidKey(ModuleWildcard, false) || !ValidKey(ModuleWildcard, true) || org.Known("bogus", false) {
		t.Fatal("module key grammar")
	}
	if pol := org.Resolve(nil, nil); pol.Allowed(key) {
		t.Error("a module capability is on by default")
	}
	if pol := org.Resolve(nil, map[string]bool{key: true}); !pol.Allowed(key) {
		t.Error("a session override does not turn a module capability on")
	}
	closed := orgWith(map[string]bool{"splits": true}, nil)
	if pol := closed.Resolve(map[string]bool{key: true}, nil); pol.Allowed(key) {
		t.Error("an org ceiling without module:* still allows a module capability")
	}
	if eff := org.EffectiveMap(nil, map[string]bool{key: true}, nil, []string{key}); !eff[key] {
		t.Errorf("EffectiveMap = %v", eff)
	}
	if _, err := DecodeStoredOverrides([]byte(`{"module:gone.publish": true}`)); err != nil {
		t.Errorf("a disabled module's stored override fails to decode: %v", err)
	}
}
