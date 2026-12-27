package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

// Config is poseidon.yaml: what a deployment's gateway, operator and vessel images are built from. Every
// repository is pinned by a version and the commit it resolved to, which Renovate bumps together.
type Config struct {
	Core Core `yaml:"core"`
	// CoreImages prefixes the name of each image core publishes: <prefix><name>:<core version>.
	CoreImages string `yaml:"coreImages,omitempty"`
	// Registry is where every image is pushed: a path, or a name prefix when it ends in "-".
	Registry string `yaml:"registry"`
	// Mirrors receive a copy of every image, by digest, under the same names and tag.
	Mirrors []string `yaml:"mirrors,omitempty" json:",omitempty"`
	// Tag is "hash" (the default: images are tagged b-<hash of this file>) or "release" (publish -tag names the
	// tag, a git tag on HEAD); a local source needs release, since it changes without this file changing.
	Tag string `yaml:"tag,omitempty" json:"-"`
	// Values is where the generated Helm values go, relative to poseidon.yaml.
	Values  string   `yaml:"values"`
	Sources []Source `yaml:"sources"`
	// root is the directory poseidon.yaml sits in.
	root string
	// lockSum is the dashboard lockfile's digest: a hashed tag covers the dashboard's dependencies too.
	lockSum string
}

// Core is the core release a build compiles against; it pins the builder too.
type Core struct {
	Version string `yaml:"version"`
	Commit  string `yaml:"commit"`
}

// Source is one git repository modules are compiled in from, or the deployment's own checkout (Local).
type Source struct {
	Git    string `yaml:"git,omitempty"`
	Ref    string `yaml:"ref,omitempty"`
	Commit string `yaml:"commit,omitempty"`
	// Local is a directory of poseidon.yaml's own repository, relative to poseidon.yaml, built from the checkout.
	Local string `yaml:"local,omitempty" json:",omitempty"`
	// Path is the directory of the Go module inside the repository; empty is its root.
	Path string `yaml:"path,omitempty"`
	// Modules are the ids compiled in; an empty list makes the source a dependency only.
	Modules []string `yaml:"modules"`
	// dir is a local source's directory, absolute.
	dir string
}

const defaultCoreImages = "ghcr.io/rapidataai/poseidon-core-"

const (
	tagHash    = "hash"
	tagRelease = "release"
)

var (
	// chartKeys are the chart's own keys under modules, which no module id may be.
	chartKeys  = []string{"preset", "compiled", "requires", "settings"}
	moduleID   = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// readConfig reads and checks poseidon.yaml; pinned also requires every commit, which only update may lack.
func readConfig(file string, pinned bool) (Config, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return Config{}, err
	}
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", file, err)
	}
	if c.CoreImages == "" {
		c.CoreImages = defaultCoreImages
	}
	if c.Tag == "" {
		c.Tag = tagHash
	}
	if c.root, err = filepath.Abs(filepath.Dir(file)); err != nil {
		return c, err
	}
	if err := c.check(); err != nil {
		return c, err
	}
	for i, s := range c.Sources {
		if s.Local == "" {
			continue
		}
		if c.Sources[i].dir, err = localDir(c.root, s.Local); err != nil {
			return c, err
		}
	}
	if lock, err := os.ReadFile(lockPath(filepath.Join(c.root, filepath.FromSlash(c.Values)))); err == nil {
		sum := sha256.Sum256(lock)
		c.lockSum = hex.EncodeToString(sum[:])
	}
	if pinned {
		return c, c.checkPinned()
	}
	return c, nil
}

func (c Config) check() error {
	var errs []error
	if !semver.IsValid(c.Core.Version) || semver.Prerelease(c.Core.Version) != "" {
		errs = append(errs, fmt.Errorf("core.version: %q is not a release tag like v0.1.101", c.Core.Version))
	}
	for i, r := range append([]string{c.Registry}, c.Mirrors...) {
		last := r[strings.LastIndex(r, "/")+1:]
		if r == "" || strings.Contains(r, "://") || strings.Contains(last, ":") || !strings.Contains(r, "/") {
			at := "registry"
			if i > 0 {
				at = fmt.Sprintf("mirrors[%d]", i-1)
			}
			errs = append(errs, fmt.Errorf("%s: name the prefix images are pushed under, like ghcr.io/acme/poseidon", at))
		}
	}
	if c.Tag != tagHash && c.Tag != tagRelease {
		errs = append(errs, fmt.Errorf("tag: %q is neither hash nor release", c.Tag))
	}
	if c.Values == "" || path.IsAbs(c.Values) || strings.HasPrefix(path.Clean(c.Values), "..") {
		errs = append(errs, fmt.Errorf("values: name a file inside the repository, like deploy/poseidon.values.yaml"))
	}
	seen := map[string]bool{}
	locals := 0
	for i, s := range c.Sources {
		at := fmt.Sprintf("sources[%d]", i)
		if s.Local != "" {
			locals++
		}
		errs = append(errs, c.checkOrigin(at, s)...)
		if p := path.Clean(s.Path); s.Path != "" && (path.IsAbs(s.Path) || p == ".." || strings.HasPrefix(p, "../")) {
			errs = append(errs, fmt.Errorf("%s.path: %q must stay inside the repository", at, s.Path))
		}
		if s.Modules == nil {
			errs = append(errs, fmt.Errorf("%s.modules: list the module ids to compile in ([] for a dependency only)", at))
		}
		for _, id := range s.Modules {
			switch {
			case !moduleID.MatchString(id):
				errs = append(errs, fmt.Errorf("%s.modules: %q is not a module id", at, id))
			case slices.Contains(chartKeys, id):
				errs = append(errs, fmt.Errorf("%s.modules: %q is reserved by the chart", at, id))
			case seen[id]:
				errs = append(errs, fmt.Errorf("%s.modules: %q is selected twice", at, id))
			}
			seen[id] = true
		}
	}
	if locals > 1 {
		errs = append(errs, errors.New("sources: at most one local source"))
	}
	return errors.Join(errs...)
}

// localDir is a local source's directory, which must resolve inside the repository poseidon.yaml sits in, links
// followed.
func localDir(root, local string) (string, error) {
	top, err := runGit(root, "", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("a local source needs poseidon.yaml in a git checkout: %w", err)
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(local)))
	if err != nil {
		return "", err
	}
	if top, err = filepath.EvalSymlinks(top); err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(top, dir); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("local source %s resolves to %s, outside the repository %s", local, dir, top)
	}
	return dir, nil
}

// checkOrigin checks where a source comes from: a local directory of this repository, or a git URL and ref.
func (c Config) checkOrigin(at string, s Source) []error {
	var errs []error
	if s.Local == "" {
		if !strings.HasPrefix(s.Git, "https://") || strings.ContainsAny(s.Git, " \t\n@") {
			errs = append(errs, fmt.Errorf("%s.git: %q must be an https:// URL without credentials", at, s.Git))
		}
		if s.Ref == "" || strings.HasPrefix(s.Ref, "-") {
			errs = append(errs, fmt.Errorf("%s.ref: name a tag, branch or full commit", at))
		}
		return errs
	}
	if l := path.Clean(s.Local); path.IsAbs(s.Local) || l == ".." || strings.HasPrefix(l, "../") {
		errs = append(errs, fmt.Errorf("%s.local: %q must stay inside the repository", at, s.Local))
	}
	if s.Git != "" || s.Ref != "" || s.Commit != "" || s.Path != "" {
		errs = append(errs, fmt.Errorf("%s: a local source takes no git, ref, commit or path", at))
	}
	if c.Tag != tagRelease {
		errs = append(errs, fmt.Errorf("%s.local: a local source changes without poseidon.yaml changing, "+
			"so it needs tag: release", at))
	}
	return errs
}

func (c Config) checkPinned() error {
	var errs []error
	if !fullCommit.MatchString(c.Core.Commit) {
		errs = append(errs, errors.New("core.commit: not pinned (run poseidon-build update)"))
	}
	for i, s := range c.Sources {
		if s.Local == "" && !fullCommit.MatchString(s.Commit) {
			errs = append(errs, fmt.Errorf("sources[%d].commit: not pinned (run poseidon-build update)", i))
		}
	}
	return errors.Join(errs...)
}

// name is the directory a source is cloned into: the repository's last path element, then its path.
func (s Source) name() string {
	if s.Local != "" {
		return "local"
	}
	n := strings.TrimSuffix(path.Base(s.Git), ".git")
	if s.Path != "" {
		n += "-" + strings.ReplaceAll(path.Clean(s.Path), "/", "-")
	}
	return n
}

// releaseTag is the tag publish -tag names, which a release-mode build pushes under.
var releaseTag string

// tag is what every image of this build is pushed under.
func (c Config) tag() string {
	if c.Tag == tagRelease {
		return releaseTag
	}
	return buildTag(c)
}

// buildTag hashes everything a build depends on, so a new module id, version, commit or registry is a new tag.
func buildTag(c Config) string {
	norm, _ := json.Marshal(struct {
		C    Config
		V    int
		Lock string `json:",omitempty"`
	}{c, tagFormat, c.lockSum})
	sum := sha256.Sum256(norm)
	return "b-" + hex.EncodeToString(sum[:])[:12]
}

// tagFormat changes when the same inputs must build different images.
const tagFormat = 1

// Images are what publish pushes beside the gateway and platform, as build found them.
type Images struct {
	Operator bool `json:"operator"`
	// GatewayBins are the modules' bin/<name> programs, built into the gateway image as /<module>-<name>.
	GatewayBins   []GatewayBin `json:"gatewayBins,omitempty"`
	PlatformPacks []string     `json:"platformPacks,omitempty"`
	CoreModules   []string     `json:"coreModules,omitempty"`
	BuiltModules  []string     `json:"builtModules,omitempty"`
}

// GatewayBin is one modules/<Module>/bin/<Name> program.
type GatewayBin struct {
	Module string `json:"module"`
	Name   string `json:"name"`
}

// file is where the binary sits in the gateway image.
func (b GatewayBin) file() string { return b.Module + "-" + b.Name }

// checkIDs refuses an image list naming anything but module ids, since build's output is untrusted.
func (im Images) checkIDs() error {
	for _, ids := range [][]string{im.PlatformPacks, im.CoreModules, im.BuiltModules} {
		for _, id := range ids {
			if !moduleID.MatchString(id) {
				return fmt.Errorf("images.json names %q, not a module id", id)
			}
		}
	}
	return nil
}
