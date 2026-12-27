// Command poseidon-build builds a deployment's gateway, operator, dashboard and vessel images from poseidon.yaml:
// update, fetch, build, publish; each holds only the credential it needs. docs/design/modules.md#building-a-deployment
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

func main() {
	if err := runCommand(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "poseidon-build:", err)
		os.Exit(1)
	}
}

func runCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: poseidon-build update|fetch|build|lock|publish|adopt-values " +
			"[-f poseidon.yaml] [-work .poseidon-build] [-values file] [-org-image Dockerfile] [-write-values] " +
			"[-core vX.Y.Z] [-source url=vX.Y.Z] [-npm dir] [-pins | -bare]")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	file := fs.String("f", "poseidon.yaml", "the build file")
	work := fs.String("work", ".poseidon-build", "scratch directory: clones, generated code, built images")
	values := fs.String("values", "", "build: a values file whose enabled modules must all be compiled in")
	orgImage := fs.String("org-image", "",
		"build, update: the org image's Dockerfile, whose poseidon-os must be, or moves to, core's release")
	writeValues := fs.Bool("write-values", false,
		"build: on stale values or lockfile, write the candidate values and out/stale and stop instead of failing")
	up := updateRequest{sources: map[string]string{}}
	fs.StringVar(&up.core, "core", "", "update: move core to this release")
	fs.Func("source", "update: move a git source to a release, as url=vX.Y.Z; repeatable", up.addSource)
	fs.StringVar(&up.npmDir, "npm", "", "update: a directory whose package.json pins the dashboard packages")
	fs.BoolVar(&up.pinsOnly, "pins", false, "update: write the pins and lockfiles only, running no module's code")
	fs.BoolVar(&up.bare, "bare", false, "update: write the versions, commits and org image's release only, "+
		"even when they do not go together: "+
		"no go.mod, lockfile or generated values, and -npm is ignored")
	fs.StringVar(&localCore, "core-dir", "", "build against this core checkout's HEAD instead of the core release")
	fs.StringVar(&releaseTag, "tag", "", "publish: the release tag, a git tag on HEAD, for a build with tag: release")
	imagesOut := fs.String("images-out", "", "publish: write the JSON list of every image reconciled at the tag here")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := readConfig(*file, args[0] != "update")
	if err != nil {
		return err
	}
	valuesFile := filepath.Join(filepath.Dir(*file), filepath.FromSlash(cfg.Values))
	abs, err := filepath.Abs(*work)
	if err != nil {
		return err
	}
	w := workdir(abs)
	switch args[0] {
	case "update":
		up.file, up.valuesFile, up.orgImage = *file, valuesFile, *orgImage
		return up.run(w)
	case "fetch":
		if err := checkPinsUnmoved(cfg); err != nil {
			return err
		}
		return fetchAll(w, cfg)
	case "build":
		if *orgImage != "" {
			if err := checkOrgImage(*orgImage, cfg.Core.Version); err != nil {
				return err
			}
		}
		p, err := planFromClones(w, cfg)
		if err != nil {
			return err
		}
		ws, err := stageWorkspace(w, cfg, p.sources)
		if err != nil {
			return err
		}
		lock := lockPath(valuesFile)
		stale, err := checkStale(w, p, ws, valuesFile, lock, *writeValues)
		if err != nil || stale {
			return err
		}
		return buildAll(w, p, ws, *values, lock)
	case "lock":
		return writeLock(w, cfg, lockPath(valuesFile))
	case "publish":
		refs, err := publishAll(w, cfg)
		if err != nil || *imagesOut == "" {
			return err
		}
		raw, _ := json.Marshal(refs)
		return os.WriteFile(*imagesOut, raw, 0o644)
	case "adopt-values":
		return adoptValues(cfg, w, w.out("poseidon.values.yaml"), valuesFile)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// checkStale fails a build whose committed values or dashboard lockfile differ from what the sources produce,
// unless it may write: then the candidate values and a marker go into out/ for the workflow's refresh job.
func checkStale(w workdir, p plan, ws workspace, valuesFile, lock string, writeValues bool) (bool, error) {
	candidate, err := lockWorkspace(ws, lock)
	if err != nil {
		return false, err
	}
	stale := false
	if have, err := os.ReadFile(lock); err != nil || !bytes.Equal(have, candidate) {
		// The values a hashed tag names follow the lockfile refresh will write, the one resolved here.
		sum := sha256.Sum256(candidate)
		p.cfg.lockSum = hex.EncodeToString(sum[:])
		p.values = renderValues(p.cfg, buildTag(p.cfg), p.images, p.report, p.facts)
		stale = true
	}
	stale = stale || checkFresh(p, valuesFile) != nil
	switch {
	case !stale:
		return false, nil
	case !writeValues:
		return false, fmt.Errorf("%s or %s %w", valuesFile, lock, errStale)
	}
	if err := os.RemoveAll(w.out()); err != nil {
		return false, err
	}
	if err := os.MkdirAll(w.out(), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(w.out("poseidon.values.yaml"), p.values, 0o644); err != nil {
		return false, err
	}
	fmt.Fprintf(os.Stderr, "%s or %s is stale; wrote the candidate values to out/ and marked the build stale\n",
		valuesFile, lock)
	return true, os.WriteFile(w.out("stale"), nil, 0o644)
}

// writeLock resolves the dashboard lockfile from the fetched sources and the checkout, running no package
// script and no source code, checks that it fetches only from the npm registry and writes it.
func writeLock(w workdir, c Config, lock string) error {
	sources, err := sourceModules(w, c)
	if err != nil {
		return err
	}
	ws, err := stageWorkspace(w, c, sources)
	if err != nil {
		return err
	}
	raw, err := lockWorkspace(ws, lock)
	if err != nil {
		return err
	}
	if err := checkLock(raw, ws.members(), ws.packageNames()); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		return err
	}
	return os.WriteFile(lock, raw, 0o644)
}

// checkPinsUnmoved refuses a tag that now names another commit than the one pinned: a release that moved.
func checkPinsUnmoved(c Config) error {
	type pin struct{ repo, ref, commit string }
	pins := []pin{}
	if localCore == "" {
		pins = append(pins, pin{coreRepo(), c.Core.Version, c.Core.Commit})
	}
	for _, s := range c.Sources {
		if s.Local == "" {
			pins = append(pins, pin{s.Git, s.Ref, s.Commit})
		}
	}
	var errs []error
	for _, p := range pins {
		commit, tag, err := resolveRef(p.repo, p.ref)
		switch {
		case err != nil:
			errs = append(errs, err)
		case tag && commit != p.commit:
			errs = append(errs, fmt.Errorf("%s tag %s now names %s, not the pinned %s", p.repo, p.ref, commit, p.commit))
		}
	}
	return errors.Join(errs...)
}

var osImageTag = regexp.MustCompile(`poseidon-(?:core-)?os:(v[0-9]+\.[0-9]+\.[0-9]+)`)

// checkOrgImage refuses an org image built on another core release than the build's: its platform would not match.
func checkOrgImage(dockerfile, core string) error {
	raw, err := os.ReadFile(dockerfile)
	if err != nil {
		return err
	}
	found := osImageTag.FindAllStringSubmatch(string(raw), -1)
	if len(found) == 0 {
		return fmt.Errorf("%s names no poseidon-os release", dockerfile)
	}
	for _, m := range found {
		if m[1] != core {
			return fmt.Errorf("%s builds on poseidon-os %s, but poseidon.yaml compiles core %s", dockerfile, m[1], core)
		}
	}
	return nil
}

// planFromClones plans a build on clones fetch made, refusing ones not at the pinned commits.
func planFromClones(w workdir, c Config) (plan, error) {
	if have, err := headCommit(w.core()); err != nil || have != c.Core.Commit {
		return plan{}, fmt.Errorf("%s is not core at %s (run poseidon-build fetch)", w.core(), c.Core.Commit)
	}
	for _, s := range c.Sources {
		if s.Local != "" {
			if err := checkClean(w.repo(s)); err != nil {
				return plan{}, err
			}
			continue
		}
		if have, err := headCommit(w.repo(s)); err != nil || have != s.Commit {
			return plan{}, fmt.Errorf("%s is not %s at %s (run poseidon-build fetch)", w.repo(s), s.Git, s.Commit)
		}
	}
	return planBuild(w, c)
}
