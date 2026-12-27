package moduleapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/envutil"
)

// SettingKind is how a setting's value parses.
type SettingKind string

// The kinds a setting can have. A bool takes 1/true/yes/on and 0/false/no/off, a duration what
// time.ParseDuration does, a url needs a scheme and a host, a list is comma-separated.
const (
	SettingString   SettingKind = "string"
	SettingBool     SettingKind = "bool"
	SettingInt      SettingKind = "int"
	SettingDuration SettingKind = "duration"
	SettingURL      SettingKind = "url"
	SettingList     SettingKind = "list"
	SettingJSON     SettingKind = "json"
)

// Setting declares one environment variable the module reads through Host.Settings or Host.Getenv.
type Setting struct {
	// Env is the variable's name; ending in "*" it covers every name computed under that prefix.
	Env  string
	Kind SettingKind
	// Default is what an unset or empty variable reads as; without one, Has reports the absence.
	Default string
	// Secret is always a string: no render can check its value, and no message prints it.
	Secret bool
	// Min and Max bound an int or duration ("1", "1m"); Max is also the most entries a list may have. "" is no bound.
	Min, Max string
	// Editable lets people change it in Settings › Modules while Helm leaves it unset. It says the
	// module reads it per request or poll, never in Provision, and needs a Label.
	Editable bool
	// Label names it on that page and Help says what it does; the page states Min and Max itself.
	Label, Help string
	// Helm is the setting's path under modules.<id> in the deployment's values, like "quotas.maxPerPerson". Core's chart
	// renders it as Env once it holds something other than null, "" or []; where "" means something, use hooks.yaml.
	// That chart never sees a sibling chart's values.yaml: only what the deployment set counts, then Default.
	Helm string
	// SecretRef reads the value from a Secret instead; a Secret setting takes this, never Helm.
	SecretRef *SecretRef
}

// SettingSource is where a setting's value comes from.
type SettingSource string

// The sources of a value, first match wins.
const (
	SourceHelm    SettingSource = "helm"
	SourceSaved   SettingSource = "saved"
	SourceDefault SettingSource = "default"
)

// Settings is the module's declared settings as they were when Host.Settings was called, each parsed as its Kind. Take
// one per request or poll: a later one sees what people saved since. A malformed Helm value fails the module before
// Provision and a malformed saved one is ignored, so a getter never sees either.
type Settings interface {
	// Has reports whether env has a value, its Default and an empty saved one included.
	Has(env string) bool
	// String is the value of a setting of any kind, trimmed unless it is Secret.
	String(env string) string
	Bool(env string) bool
	Int(env string) int
	Duration(env string) time.Duration
	List(env string) []string
	// JSON decodes a json setting into the value into points to, leaving it alone when env has none.
	JSON(env string, into any) error
}

// coreEnv are core's own variables a module may read undeclared, itself or through a pkg/ helper
// (blobstore, podlayout, writerunsapi, machineprofile). Manifest.Settings may name none of them.
var coreEnv = []string{
	"CREDENTIAL_SECRET", "DRY_RUN", "GATEWAY_PUBLIC_URL", "OIDC_SESSION_COOKIE_NAME",
	"OTEL_EXPORTER_OTLP_ENDPOINT", "POSEIDON_BLOB_*", "POSEIDON_LOGS_ENABLED", "POSEIDON_LOG_CONSOLE",
	"POSEIDON_ORG_CA_CERT_KEYS", "POSEIDON_ORG_ENV_SECRET", "POSEIDON_PLATFORM_*", "POSEIDON_RUNNER_CONNECTORS",
	"POSEIDON_RUNNER_MODE", "POSEIDON_RUN_CREDENTIALS_DIR", "POSEIDON_RUN_GATEWAY_URL", "POSEIDON_RUN_POD_*",
	"POSEIDON_S3_*", "POSEIDON_SESSION_STORAGE_CLASS", "POSEIDON_VCS_*", "POSEIDON_VESSEL_MACHINE_PROFILES",
	"VESSEL_IMAGE",
}

var settingEnvPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*\*?$`)

func envMatches(pattern, env string) bool {
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(env, prefix)
	}
	return pattern == env
}

func isCoreEnv(env string) bool {
	return slices.ContainsFunc(coreEnv, func(p string) bool { return envMatches(p, env) })
}

// setting is env's declaration, an exact name before a "*" one; Kind is empty when the manifest may read env
// without one in Settings.
func (m Manifest) setting(env string) (Setting, bool) {
	for _, s := range m.Settings {
		if s.Env == env {
			return s, true
		}
	}
	for _, s := range m.Settings {
		if envMatches(s.Env, env) {
			return s, true
		}
	}
	return Setting{Env: env}, isCoreEnv(env) ||
		slices.Contains(m.HostEnv, env) || slices.Contains(m.NamespaceEnv, env)
}

// CheckSettings parses every declared setting as Settings will and names each malformed one.
func (m Manifest) CheckSettings(getenv func(string) string) error {
	var errs []error
	for _, s := range m.Settings {
		if raw := getenv(s.Env); strings.TrimSpace(raw) != "" {
			if _, err := s.parse(raw); err != nil {
				errs = append(errs, s.named(raw, err))
			}
		}
	}
	return errors.Join(errs...)
}

// named is parse's error for a log: with the variable, and its value where that can hold no credential.
func (s Setting) named(raw string, err error) error {
	switch s.Kind {
	case SettingBool, SettingInt, SettingDuration:
		return fmt.Errorf("%s is %q: %w", s.Env, strings.TrimSpace(raw), err)
	}
	return fmt.Errorf("%s: %w", s.Env, err)
}

// CheckSaved refuses text a saved row of s may not hold, in words for the page that never name the variable. Only a
// string or a list may be saved empty.
func (s Setting) CheckSaved(text string) error {
	if strings.TrimSpace(text) == "" && s.Kind != SettingString && s.Kind != SettingList {
		return errors.New("must have a value")
	}
	_, err := s.parse(text)
	return err
}

// Resolve is s's text and where it comes from: env's value, else an editable setting's saved row, else the default.
// invalid says why a saved row is ignored, even one a Helm value covers.
func (s Setting) Resolve(env string, saved map[string]string) (text string, from SettingSource, invalid error) {
	row, ok := saved[s.Env]
	ok = ok && s.Editable
	if ok {
		invalid = s.CheckSaved(row)
	}
	switch {
	case strings.TrimSpace(env) != "":
		return env, SourceHelm, invalid
	case ok && invalid == nil:
		return row, SourceSaved, nil
	}
	return s.Default, SourceDefault, invalid
}

func (m Manifest) validateSettings() error {
	for i, s := range m.Settings {
		if s.Editable && (slices.Contains(m.HostEnv, s.Env) || slices.Contains(m.NamespaceEnv, s.Env)) {
			return fmt.Errorf("module %s: setting %s: the gateway reads HostEnv and NamespaceEnv at start, so neither is editable", m.ID, s.Env)
		}
		if err := s.validate(); err != nil {
			return fmt.Errorf("module %s: setting %q: %w", m.ID, s.Env, err)
		}
		if slices.ContainsFunc(m.Settings[:i], func(o Setting) bool { return o.Env == s.Env }) {
			return fmt.Errorf("module %s: setting %s is declared twice", m.ID, s.Env)
		}
	}
	return nil
}

func (s Setting) validate() error {
	prefix, computed := strings.CutSuffix(s.Env, "*")
	switch {
	case !settingEnvPattern.MatchString(s.Env):
		return errors.New("not an env var name")
	case isCoreEnv(s.Env) || computed && slices.ContainsFunc(coreEnv, func(e string) bool { return strings.HasPrefix(e, prefix) }):
		return errors.New("core owns this variable; read it without declaring it")
	case (s.Secret || computed) && (s.Kind != SettingString || s.Default != ""):
		return errors.New("a secret or computed name is a string without a default")
	case s.Min != "" && s.Kind != SettingInt && s.Kind != SettingDuration:
		return errors.New("only an int or a duration has a minimum")
	case s.Max != "" && s.Kind != SettingInt && s.Kind != SettingDuration && s.Kind != SettingList:
		return errors.New("only an int, a duration or a list has a maximum")
	case s.Editable && (s.Secret || computed || strings.TrimSpace(s.Label) == ""):
		return errors.New("an editable setting needs a Label and is neither a secret nor a computed name")
	}
	if err := s.validateHelm(computed); err != nil {
		return err
	}
	bound := Setting{Env: s.Env, Kind: s.Kind}
	if s.Kind == SettingList {
		bound.Kind = SettingInt
	}
	for _, v := range []string{s.Min, s.Max} {
		if _, err := bound.parse(v); err != nil {
			return fmt.Errorf("bound: %w", err)
		}
	}
	if _, err := s.parse(s.Default); err != nil {
		return fmt.Errorf("default: %w", err)
	}
	return nil
}

// parse is the one parser of a setting's value; its errors say what the value must be. An empty value parses as its kind's zero.
func (s Setting) parse(raw string) (any, error) {
	v := strings.TrimSpace(raw)
	switch s.Kind {
	case SettingString:
		if s.Secret {
			return raw, nil
		}
		return v, nil
	case SettingBool:
		switch strings.ToLower(v) {
		case "1", "true", "yes", "on":
			return true, nil
		case "", "0", "false", "no", "off":
			return false, nil
		}
		return false, errors.New("must be true or false")
	case SettingInt:
		return parseBounded(s, v, strconv.Atoi, errors.New("must be a whole number"))
	case SettingDuration:
		return parseBounded(s, v, time.ParseDuration, errors.New("must be a duration like 30m or 4h"))
	case SettingURL:
		if u, err := url.Parse(v); v != "" && (err != nil || u.Scheme == "" || u.Host == "") {
			return "", errors.New("must be an absolute URL")
		}
		return v, nil
	case SettingList:
		out := envutil.StringSliceValue(v)
		if most, _ := strconv.Atoi(s.Max); s.Max != "" && len(out) > most {
			return nil, fmt.Errorf("must have at most %s entries", s.Max)
		}
		return out, nil
	case SettingJSON:
		if v != "" && !json.Valid([]byte(v)) {
			return "", errors.New("must be valid JSON")
		}
		return v, nil
	}
	return nil, fmt.Errorf("unknown kind %q", s.Kind)
}

func parseBounded[T int | time.Duration](s Setting, v string, parse func(string) (T, error), malformed error) (T, error) {
	if v == "" {
		return 0, nil
	}
	n, err := parse(v)
	if err != nil {
		return 0, malformed
	}
	if s.Min != "" {
		if least, _ := parse(s.Min); n < least {
			return 0, fmt.Errorf("must be at least %s", inWords(least))
		}
	}
	if s.Max != "" {
		if most, _ := parse(s.Max); n > most {
			return 0, fmt.Errorf("must be at most %s", inWords(most))
		}
	}
	return n, nil
}

// inWords is a bound as a person says it: "10", "1 minute", "6 hours".
func inWords(bound any) string {
	d, ok := bound.(time.Duration)
	if !ok {
		return fmt.Sprint(bound)
	}
	for _, u := range []struct {
		size time.Duration
		name string
	}{{time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		if n := d / u.size; d%u.size == 0 && n != 0 {
			if n == 1 {
				return "1 " + u.name
			}
			return fmt.Sprintf("%d %ss", n, u.name)
		}
	}
	return d.String()
}

// SettingsSource is what a Host builds its module's Settings from.
type SettingsSource struct {
	Manifest Manifest
	Getenv   func(string) string
	// Saved is the module's saved rows by variable; NewSettings takes them once, and the map must not change after.
	Saved func() map[string]string
	// Provisioning is whether the module is still in Provision, where an editable setting must not be read.
	Provisioning func() bool
	// Report hears a read the manifest does not cover, one as another kind than it declares, an editable setting read
	// in Provision and a saved row that is ignored. The read is answered all the same: an allowlist that reads as
	// empty may mean "anything".
	Report func(env string, err error)
}

// NewSettings is the snapshot Host.Settings returns.
func NewSettings(src SettingsSource) *DeclaredSettings {
	d := &DeclaredSettings{src: src}
	if src.Saved != nil {
		d.saved = src.Saved()
	}
	return d
}

// DeclaredSettings implements Settings over the environment and the saved rows.
type DeclaredSettings struct {
	src   SettingsSource
	saved map[string]string
}

var _ Settings = (*DeclaredSettings)(nil)

// Getenv is env's raw value, else its declared default (Host.Getenv).
func (d *DeclaredSettings) Getenv(env string) string {
	_, raw, _ := d.read(env)
	return raw
}

func (d *DeclaredSettings) read(env string) (Setting, string, SettingSource) {
	s, declared := d.src.Manifest.setting(env)
	if !declared {
		d.report(env, fmt.Errorf("module %s reads %s, which its Manifest.Settings does not declare", d.src.Manifest.ID, env))
	}
	if s.Editable && d.src.Provisioning != nil && d.src.Provisioning() {
		d.report(env, fmt.Errorf("module %s reads %s in Provision, so an edit would not reach it: read it per request or poll", d.src.Manifest.ID, env))
	}
	raw, from, invalid := s.Resolve(d.src.Getenv(env), d.saved)
	if invalid != nil {
		d.report(env, fmt.Errorf("module %s ignores the saved %w", d.src.Manifest.ID, s.named(d.saved[env], invalid)))
	}
	return s, raw, from
}

func (d *DeclaredSettings) report(env string, err error) {
	if d.src.Report != nil {
		d.src.Report(env, err)
	}
}

// Has implements Settings.
func (d *DeclaredSettings) Has(env string) bool {
	_, raw, from := d.read(env)
	return raw != "" || from == SourceSaved
}

// String implements Settings.
func (d *DeclaredSettings) String(env string) string {
	s, raw, _ := d.read(env)
	if s.Secret {
		return raw
	}
	return strings.TrimSpace(raw)
}

// Bool implements Settings.
func (d *DeclaredSettings) Bool(env string) bool { return readAs[bool](d, env, SettingBool) }

// Int implements Settings.
func (d *DeclaredSettings) Int(env string) int { return readAs[int](d, env, SettingInt) }

// Duration implements Settings.
func (d *DeclaredSettings) Duration(env string) time.Duration {
	return readAs[time.Duration](d, env, SettingDuration)
}

// List implements Settings.
func (d *DeclaredSettings) List(env string) []string { return readAs[[]string](d, env, SettingList) }

// JSON implements Settings.
func (d *DeclaredSettings) JSON(env string, into any) error {
	raw := readAs[string](d, env, SettingJSON)
	if raw == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), into); err != nil {
		return fmt.Errorf("%s: %w", env, err)
	}
	return nil
}

func readAs[T any](d *DeclaredSettings, env string, kind SettingKind) T {
	s, raw, _ := d.read(env)
	if s.Kind != "" && s.Kind != kind {
		d.report(env, fmt.Errorf("module %s reads %s as a %s but declares it a %s", d.src.Manifest.ID, env, kind, s.Kind))
	}
	declared := s
	s.Kind = kind
	v, err := s.parse(raw)
	if err != nil {
		d.report(env, declared.named(raw, err))
		v, _ = s.parse(s.Default)
	}
	out, _ := v.(T)
	return out
}
