package writerunsapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

type credState int

const (
	credOK credState = iota
	credAbsent
	credUnreadable
	credBlank
)

type credFault struct {
	key string
	err error
}

type credGap struct {
	dir        string
	unreadable []credFault
	blank      []string
	absent     []string
}

func (g credGap) ok() bool {
	return len(g.unreadable) == 0 && len(g.blank) == 0 && len(g.absent) == 0
}

func probeCredential(path string) (credState, error) {
	b, err := os.ReadFile(path)
	switch {
	case err == nil && len(strings.TrimSpace(string(b))) == 0:
		return credBlank, nil
	case err == nil:
		return credOK, nil
	case errors.Is(err, fs.ErrNotExist):
		return credAbsent, nil
	default:
		return credUnreadable, err
	}
}

func faultLabels(faults []credFault) []string {
	out := make([]string, 0, len(faults))
	for _, f := range faults {
		reason := "unreadable"
		var pe *fs.PathError
		switch {
		case errors.As(f.err, &pe):
			reason = pe.Err.Error()
		case f.err != nil:
			reason = f.err.Error()
		}
		out = append(out, fmt.Sprintf("%s (%s)", f.key, reason))
	}
	return out
}

func (g credGap) reason(def Definition) string {
	parts := make([]string, 0, 3)
	if len(g.unreadable) > 0 {
		parts = append(parts, fmt.Sprintf(
			"the credential for %s IS present in %s but the gateway cannot read it — "+
				"the identity exists and does not need provisioning, "+
				"so the broken part is the projection: check the Secret volume's defaultMode against the user the gateway runs as "+
				"(securityContext.runAsUser / fsGroup)",
			strings.Join(faultLabels(g.unreadable), ", "), g.dir))
	}
	if len(g.blank) > 0 {
		parts = append(parts, fmt.Sprintf(
			"the credential file for %s in %s is present but empty — the key exists with no value behind it, "+
				"so the source secret is what needs fixing, not the identity",
			strings.Join(g.blank, ", "), g.dir))
	}
	if len(g.absent) > 0 {
		parts = append(parts, fmt.Sprintf(
			"the gateway has no credential for %s: it is not provisioned, "+
				"so an operator has to create the identity and project it into %s before this can be approved",
			strings.Join(g.absent, ", "), g.dir))
	}
	return fmt.Sprintf("capability %q cannot be granted in this deployment (phase %d): %s.",
		def.Name, def.Phase, strings.Join(parts, "; "))
}

type staticEntry struct {
	def     Definition
	invalid error
}

// StaticProvider serves file-mounted credentials from <credentialsDir>/<slug>/<KEY> with live
// disk probing, optional ScopeAllowlistEnv enforcement, and startup credential auditing.
type StaticProvider struct {
	BaseProvider
	credentialsDir string
	entries        []staticEntry
	byName         map[string]staticEntry
	allowlists     map[string][]string
}

// NewStaticProvider creates a Provider for static file-mounted capabilities.
func NewStaticProvider(getenv func(string) string, defs ...Definition) *StaticProvider {
	if getenv == nil {
		getenv = os.Getenv
	}
	p := &StaticProvider{
		credentialsDir: resolveCredentialsDir(getenv),
		entries:        make([]staticEntry, 0, len(defs)),
		byName:         map[string]staticEntry{},
		allowlists:     map[string][]string{},
	}
	for _, def := range defs {
		d := def
		d.Name = strings.TrimSpace(d.Name)
		d.EnvKeys = slices.Clone(d.EnvKeys)
		d.GrantKinds = slices.Clone(d.GrantKinds)
		entry := staticEntry{def: d, invalid: validateDefinition(d)}
		p.entries = append(p.entries, entry)
		if entry.invalid == nil {
			p.byName[d.Name] = entry
			if d.ScopeAllowlistEnv != "" {
				if scopes := parseScopeList(getenv(d.ScopeAllowlistEnv)); len(scopes) > 0 {
					p.allowlists[d.Name] = scopes
				}
			}
		}
	}
	return p
}

func parseScopeList(raw string) []string {
	var scopes []string
	for s := range strings.SplitSeq(strings.TrimSpace(raw), ",") {
		if s = strings.TrimSpace(s); s != "" {
			scopes = append(scopes, s)
		}
	}
	return scopes
}

func (p *StaticProvider) probe(def Definition) credGap {
	gap := credGap{dir: filepath.Join(p.credentialsDir, slug(def.Name))}
	for _, key := range def.EnvKeys {
		state, err := probeCredential(filepath.Join(gap.dir, key))
		switch state {
		case credUnreadable:
			gap.unreadable = append(gap.unreadable, credFault{key: key, err: err})
		case credBlank:
			gap.blank = append(gap.blank, key)
		case credAbsent:
			gap.absent = append(gap.absent, key)
		case credOK:
		}
	}
	return gap
}

// noScopes is why a capability whose scope allowlist is empty grants no scope: an unset variable is no permission.
func noScopes(def Definition) string {
	return fmt.Sprintf("capability %q cannot be granted in this deployment: %s names no scope it may reach", def.Name, def.ScopeAllowlistEnv)
}

func (p *StaticProvider) checkScope(ref Ref, def Definition) (string, error) {
	if ref.Scope == "" || def.ScopeAllowlistEnv == "" {
		return ref.Scope, nil
	}
	allowed := p.allowlists[def.Name]
	if len(allowed) == 0 {
		return "", errors.New(noScopes(def))
	}
	for _, s := range allowed {
		if strings.EqualFold(s, ref.Scope) {
			return s, nil
		}
	}
	return "", fmt.Errorf("capability %q may not name scope %q; %s allows: %s",
		ref.Name, ref.Scope, def.ScopeAllowlistEnv, strings.Join(allowed, ", "))
}

// Catalog probes credentials live on disk on every call so secret rotations take effect immediately.
func (p *StaticProvider) Catalog() []ProviderCapability {
	out := make([]ProviderCapability, 0, len(p.entries))
	for _, e := range p.entries {
		c := ProviderCapability{
			Definition: e.def,
			Scopes:     slices.Clone(p.allowlists[e.def.Name]),
		}
		if e.invalid != nil {
			c.Unavailable = e.invalid.Error()
			out = append(out, c)
			continue
		}
		gap := p.probe(e.def)
		switch {
		case !gap.ok():
			c.Unavailable = gap.reason(e.def)
		case e.def.Scope == ScopeRequired && e.def.ScopeAllowlistEnv != "" && len(c.Scopes) == 0:
			c.Unavailable = noScopes(e.def)
		default:
			c.Available = true
		}
		out = append(out, c)
	}
	return out
}

// ValidateFor enforces each capability's ScopeAllowlistEnv and rejects multiple scopes for one static capability.
func (p *StaticProvider) ValidateFor(_ context.Context, _ moduleapi.Person, refs []Ref) error {
	seenScope := map[string]string{}
	for _, ref := range refs {
		e, ok := p.byName[ref.Name]
		if !ok {
			return fmt.Errorf("unknown capability %q", ref.Name)
		}
		if e.invalid != nil {
			return e.invalid
		}
		canon, err := p.checkScope(ref, e.def)
		if err != nil {
			return err
		}
		if canon != "" {
			if prev, dup := seenScope[e.def.Name]; dup && !strings.EqualFold(prev, canon) {
				return fmt.Errorf("capability %q cannot take multiple scopes (%q and %q) in one run", e.def.Name, prev, canon)
			}
			seenScope[e.def.Name] = canon
		}
	}
	return nil
}

// Resolve reads each granted capability's credential files fresh on every claim.
func (p *StaticProvider) Resolve(_ context.Context, _ moduleapi.Person, refs []Ref, _ []runspec.AccessGrant) (Resolved, error) {
	env := map[string]string{}
	seenScope := map[string]string{}
	for _, ref := range refs {
		e, ok := p.byName[ref.Name]
		if !ok {
			return Resolved{}, fmt.Errorf("unknown capability %q", ref.Name)
		}
		if e.invalid != nil {
			return Resolved{}, e.invalid
		}
		canon, err := p.checkScope(ref, e.def)
		if err != nil {
			return Resolved{}, err
		}
		if canon != "" {
			if prev, dup := seenScope[e.def.Name]; dup && !strings.EqualFold(prev, canon) {
				return Resolved{}, fmt.Errorf("capability %q cannot take multiple scopes (%q and %q) in one run", e.def.Name, prev, canon)
			}
			seenScope[e.def.Name] = canon
		}
		dir := filepath.Join(p.credentialsDir, slug(e.def.Name))
		for _, key := range e.def.EnvKeys {
			b, err := os.ReadFile(filepath.Join(dir, key))
			if err != nil {
				return Resolved{}, fmt.Errorf("capability %q: credential %s is not available: %w", e.def.Name, key, err)
			}
			val := strings.TrimRight(string(b), "\r\n")
			if strings.TrimSpace(val) == "" {
				return Resolved{}, fmt.Errorf("capability %q: credential %s is empty", e.def.Name, key)
			}
			env[key] = val
		}
		if ref.Scope != "" {
			env[ScopeEnvKey(e.def.Name)] = ref.Scope
		}
		if len(e.def.EnvKeys) == 0 {
			if err := readPassthrough(dir, env); err != nil {
				return Resolved{}, fmt.Errorf("capability %q: %w", e.def.Name, err)
			}
		}
	}
	return Resolved{Env: env}, nil
}

// Audit logs unreadable or blank mounted credential files and unset scope allowlists once at gateway boot.
func (p *StaticProvider) Audit(log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	for _, e := range p.entries {
		if e.invalid != nil {
			continue
		}
		if e.def.ScopeAllowlistEnv != "" {
			if _, ok := p.allowlists[e.def.Name]; !ok {
				log.Warn("run capability scope allowlist env is unset or empty; every scope is refused",
					"capability", e.def.Name, "env", e.def.ScopeAllowlistEnv)
			}
		}
		if len(e.def.EnvKeys) == 0 {
			continue
		}
		gap := p.probe(e.def)
		if len(gap.unreadable) > 0 {
			log.Warn("run capability credential is present but unreadable",
				"capability", e.def.Name, "dir", gap.dir,
				"keys", strings.Join(faultLabels(gap.unreadable), ", "))
		}
		if len(gap.blank) > 0 {
			log.Warn("run capability credential is present but empty",
				"capability", e.def.Name, "dir", gap.dir,
				"keys", strings.Join(gap.blank, ", "))
		}
	}
}
