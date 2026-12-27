package moduleapi

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSettingDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings []Setting
		want     string // "" is valid
	}{
		{"every kind", []Setting{{Env: "A", Kind: SettingString}, {Env: "B", Kind: SettingBool, Default: "true"},
			{Env: "C", Kind: SettingInt, Default: "0", Min: "0"}, {Env: "D", Kind: SettingDuration, Default: "1h", Min: "1m"},
			{Env: "E", Kind: SettingURL}, {Env: "F", Kind: SettingList}, {Env: "G", Kind: SettingJSON, Default: "{}"},
			{Env: "H_*", Kind: SettingString, Secret: true}}, ""},
		{"unknown kind", []Setting{{Env: "A", Kind: "number"}}, "unknown kind"},
		{"not a name", []Setting{{Env: "a*b", Kind: SettingString}}, "not an env var name"},
		{"declared twice", []Setting{{Env: "A", Kind: SettingString}, {Env: "A", Kind: SettingBool}}, "declared twice"},
		{"core's variable", []Setting{{Env: "GATEWAY_PUBLIC_URL", Kind: SettingURL}}, "core owns"},
		{"core's computed variable", []Setting{{Env: "POSEIDON_VCS_HOST", Kind: SettingString}}, "core owns"},
		{"a prefix over core's", []Setting{{Env: "POSEIDON_*", Kind: SettingString}}, "core owns"},
		{"typed secret", []Setting{{Env: "A", Kind: SettingInt, Secret: true}}, "string without a default"},
		{"secret with a default", []Setting{{Env: "A", Kind: SettingString, Secret: true, Default: "x"}}, "string without a default"},
		{"typed computed name", []Setting{{Env: "A_*", Kind: SettingInt}}, "string without a default"},
		{"minimum of a string", []Setting{{Env: "A", Kind: SettingString, Min: "1"}}, "minimum"},
		{"minimum of a list", []Setting{{Env: "A", Kind: SettingList, Min: "1"}}, "minimum"},
		{"malformed minimum", []Setting{{Env: "A", Kind: SettingInt, Min: "1m"}}, "bound"},
		{"malformed maximum", []Setting{{Env: "A", Kind: SettingList, Max: "many"}}, "bound"},
		{"maximum of a bool", []Setting{{Env: "A", Kind: SettingBool, Max: "1"}}, "maximum"},
		{"default over the maximum", []Setting{{Env: "A", Kind: SettingList, Default: "a,b", Max: "1"}}, "at most 1"},
		{"editable", []Setting{{Env: "A", Kind: SettingInt, Default: "0", Max: "9", Editable: true, Label: "A"}}, ""},
		{"editable without a label", []Setting{{Env: "A", Kind: SettingInt, Editable: true}}, "needs a Label"},
		{"editable secret", []Setting{{Env: "A", Kind: SettingString, Secret: true, Editable: true, Label: "A"}}, "neither a secret"},
		{"editable host", []Setting{{Env: "HOST_URL", Kind: SettingURL, Editable: true, Label: "A"}}, "HostEnv"},
		{"a Helm path and Secret refs", []Setting{{Env: "A", Kind: SettingInt, Helm: "quotas.maxPerPerson"},
			{Env: "B", Kind: SettingString, Secret: true, SecretRef: &SecretRef{Name: "secretName", Key: "token"}},
			{Env: "C", Kind: SettingString, SecretRef: &SecretRef{Name: "hf.secretName", KeyPath: "userKey"}}}, ""},
		{"a Helm path with the module's id", []Setting{{Env: "A", Kind: SettingString, Helm: "crm-slack.teamID"}}, "not a path under"},
		{"two sources", []Setting{{Env: "A", Kind: SettingString, Helm: "a", SecretRef: &SecretRef{Name: "b", Key: "c"}}}, "two sources"},
		{"a secret in the values", []Setting{{Env: "A", Kind: SettingString, Secret: true, Helm: "token"}}, "from a SecretRef"},
		{"a Secret without a key", []Setting{{Env: "A", Kind: SettingString, SecretRef: &SecretRef{Name: "secretName"}}}, "needs a Key"},
		{"a Secret with two keys", []Setting{{Env: "A", Kind: SettingString, SecretRef: &SecretRef{Name: "secretName", Key: "a", KeyPath: "b"}}}, "not both"},
		{"a Secret without a name", []Setting{{Env: "A", Kind: SettingString, SecretRef: &SecretRef{Key: "k"}}}, "not a path under"},
		{"a computed name with a path", []Setting{{Env: "A_*", Kind: SettingString, Helm: "keys"}}, "hooks.yaml"},
		{"default below the minimum", []Setting{{Env: "A", Kind: SettingInt, Default: "0", Min: "1"}}, "at least 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Manifest{ID: "x", Title: "X", Owners: []string{"@o"}, HostEnv: []string{"HOST_URL"}, Settings: tc.settings}.Validate()
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSavedSettings(t *testing.T) {
	man := Manifest{ID: "x", Settings: []Setting{
		{Env: "INT", Kind: SettingInt, Default: "5", Min: "0", Max: "9", Label: "Int", Editable: true},
		{Env: "LIST", Kind: SettingList, Default: "a,b", Max: "2", Label: "List", Editable: true},
		{Env: "FIXED", Kind: SettingInt, Default: "5"},
	}}
	for _, tc := range []struct {
		name, env, helm string
		saved           *string
		want            string // the value, its source and whether the row was reported as ignored
	}{
		{"no row", "INT", "", nil, "5 default false"},
		{"a row", "INT", "", new("0"), "0 saved false"},
		{"a row under a Helm value", "INT", "7", new("3"), "7 helm false"},
		{"a row over its bound", "INT", "", new("10"), "5 default true"},
		{"an empty row", "INT", "", new(""), "5 default true"},
		{"a bad row under a Helm value", "INT", "7", new("x"), "7 helm true"},
		{"an empty list", "LIST", "", new(""), " saved false"},
		{"too long a list", "LIST", "", new("a,b,c"), "a,b default true"},
		{"a row of a setting nobody may edit", "FIXED", "", new("3"), "5 default false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := map[string]string{}
			if tc.saved != nil {
				saved[tc.env] = *tc.saved
			}
			reported := false
			getenv := func(string) string { return tc.helm }
			s := NewSettings(SettingsSource{Manifest: man, Getenv: getenv, Saved: func() map[string]string { return saved },
				Report: func(string, error) { reported = true }})
			decl, _ := man.setting(tc.env)
			_, from, _ := decl.Resolve(tc.helm, saved)
			if got := fmt.Sprintf("%s %s %v", s.String(tc.env), from, reported); got != tc.want {
				t.Errorf("read %q, want %q", got, tc.want)
			}
			if err := man.CheckSettings(getenv); err != nil {
				t.Errorf("a saved row failed the module: %v", err)
			}
		})
	}
}

func TestSettingValues(t *testing.T) {
	man := Manifest{ID: "x", HostEnv: []string{"HOST_URL"}, NamespaceEnv: []string{"DEFAULTED_NS"}, Settings: []Setting{
		{Env: "DEFAULTED_NS", Kind: SettingString, Default: "apps"},
		{Env: "STR", Kind: SettingString, Default: "fallback"}, {Env: "BOOL", Kind: SettingBool, Default: "true"},
		{Env: "INT", Kind: SettingInt, Default: "5", Min: "0"}, {Env: "DUR", Kind: SettingDuration, Default: "1h", Min: "1m"},
		{Env: "URL", Kind: SettingURL}, {Env: "LIST", Kind: SettingList}, {Env: "JSON", Kind: SettingJSON},
		{Env: "KEY_*", Kind: SettingString, Secret: true},
	}}
	for _, tc := range []struct {
		env, raw string
		get      func(Settings, string) any
		want     any
		check    string // what CheckSettings says of it
		reported bool
	}{
		{"STR", "", func(s Settings, e string) any { return s.String(e) }, "fallback", "", false},
		{"STR", " a ", func(s Settings, e string) any { return s.String(e) }, "a", "", false},
		{"KEY_1", " a\n", func(s Settings, e string) any { return s.String(e) }, " a\n", "", false},
		{"BOOL", " ", func(s Settings, e string) any { return s.Bool(e) }, true, "", false},
		{"BOOL", "Off", func(s Settings, e string) any { return s.Bool(e) }, false, "", false},
		{"BOOL", "maybe", func(s Settings, e string) any { return s.Bool(e) }, true, `BOOL is "maybe"`, true},
		{"INT", "0", func(s Settings, e string) any { return s.Int(e) }, 0, "", false},
		{"INT", "-1", func(s Settings, e string) any { return s.Int(e) }, 5, "at least 0", true},
		{"INT", "2.5", func(s Settings, e string) any { return s.Int(e) }, 5, "whole number", true},
		{"DUR", "90m", func(s Settings, e string) any { return s.Duration(e) }, 90 * time.Minute, "", false},
		{"DUR", "0", func(s Settings, e string) any { return s.Duration(e) }, time.Hour, "at least 1 minute", true},
		{"URL", "", func(s Settings, e string) any { return s.Has(e) }, false, "", false},
		{"URL", "example.com", func(s Settings, e string) any { return s.Has(e) }, true, "absolute URL", false},
		{"LIST", "a, ,b", func(s Settings, e string) any { return strings.Join(s.List(e), "|") }, "a|b", "", false},
		{"JSON", "{", func(s Settings, e string) any { return s.String(e) }, "{", "must be valid JSON", false},
		{"JSON", `[1,2]`, func(s Settings, e string) any {
			var n []int
			err := s.JSON(e, &n)
			return fmt.Sprint(n, err)
		}, "[1 2] <nil>", "", false},
		{"JSON", "", func(s Settings, e string) any {
			n := 3
			err := s.JSON(e, &n)
			return fmt.Sprint(n, err)
		}, "3 <nil>", "", false},
		{"JSON", `"x"`, func(s Settings, e string) any { return s.JSON(e, new(int)) != nil }, true, "", false},
		{"LIST", "Frontend Dev , b", func(s Settings, e string) any { return strings.Join(s.List(e), "|") }, "Frontend Dev|b", "", false},
		{"DEFAULTED_NS", "", func(s Settings, e string) any { return s.String(e) }, "apps", "", false},
		{"STR", "7", func(s Settings, e string) any { return s.Int(e) }, 7, "", true},
		{"HOST_URL", "u", func(s Settings, e string) any { return s.String(e) }, "u", "", false},
		{"POSEIDON_S3_REGION", "r", func(s Settings, e string) any { return s.String(e) }, "r", "", false},
		{"UNDECLARED", "live", func(s Settings, e string) any { return s.String(e) }, "live", "", true},
	} {
		t.Run(tc.env+"="+tc.raw, func(t *testing.T) {
			getenv := func(k string) string { return map[string]string{tc.env: tc.raw}[k] }
			var reported []string
			s := NewSettings(SettingsSource{Manifest: man, Getenv: getenv, Report: func(env string, _ error) { reported = append(reported, env) }})
			if got := tc.get(s, tc.env); got != tc.want {
				t.Errorf("read %v, want %v", got, tc.want)
			}
			if slices.Contains(reported, tc.env) != tc.reported {
				t.Errorf("reported %v, want %v", reported, tc.reported)
			}
			err := man.CheckSettings(getenv)
			if (err == nil) != (tc.check == "") || err != nil && !strings.Contains(err.Error(), tc.check) {
				t.Errorf("CheckSettings = %v, want %q", err, tc.check)
			}
		})
	}
}
