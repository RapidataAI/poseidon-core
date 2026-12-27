package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// image names the build pushes under Config.Registry.
const (
	imageGateway  = "gateway"
	imageOperator = "operator"
	imagePlatform = "platform"
	imageModule   = "module-"
)

// image is a name under the registry, which is a path or, ending in "-", a name prefix.
func (c Config) image(name string) string { return imageName(c.Registry, name) }

func imageName(prefix, name string) string {
	if strings.HasSuffix(prefix, "-") {
		return prefix + name
	}
	return strings.TrimSuffix(prefix, "/") + "/" + name
}

// coreImage is one of core's published images at the core release.
func (c Config) coreImage(name string) string { return c.CoreImages + name + ":" + c.Core.Version }

type repoTag struct {
	Repository string `yaml:"repository"`
	Tag        string `yaml:"tag,omitempty"`
}

type chartExposure struct {
	Name string `yaml:"name"`
	Port int32  `yaml:"port"`
	SSO  bool   `yaml:"sso"`
}

type chartModule struct {
	VesselImage     bool            `yaml:"vesselImage,omitempty"`
	VesselExposures []chartExposure `yaml:"vesselExposures,omitempty"`
	HooksTemplate   string          `yaml:"hooksTemplate,omitempty"`
}

type chartValues struct {
	Global struct {
		ImageTag        string `yaml:"imageTag,omitempty"`
		RequireChartTag bool   `yaml:"requireChartTag,omitempty"`
	} `yaml:"global"`
	Images struct {
		Gateway  repoTag `yaml:"gateway"`
		Operator repoTag `yaml:"operator"`
		Platform repoTag `yaml:"platform"`
		Modules  repoTag `yaml:"modules"`
	} `yaml:"images"`
	Gateway *struct {
		Sidebar struct {
			OrgRules string `yaml:"orgRules"`
		} `yaml:"sidebar"`
	} `yaml:"gateway,omitempty"`
	Modules map[string]chartModule `yaml:"modules,omitempty"`
}

// deployFacts are what the values carry from the sources' and core's files: each module's hooks.yaml and settings, the
// org's sidebar rules, the module ids compiled in and core's keys sibling charts read. adopt-values reads them again,
// so build's copy is checked, never trusted.
type deployFacts struct {
	Hooks    map[string]string // module id → hooks.yaml
	Settings map[string]any    // modules.settings: module id → its part of the source's helm/module-settings.yaml
	OrgRules string
	Compiled []string       // modules.compiled: core's own ids (its chart default) and every selected one
	CoreKeys map[string]any // core's chart default at each path the sources' charts read, none inside another
}

// builtPaths are the values the build itself writes, so no source asks for core's default of one.
var builtPaths = []string{"global.imageTag", "global.requireChartTag", "images.gateway", "images.operator",
	"images.platform", "images.modules", "gateway.sidebar.orgRules", "modules"}

// holdsPath reports whether path is outer or lies inside it.
func holdsPath(outer, path string) bool { return outer == path || strings.HasPrefix(path, outer+".") }

// readCoreKeys are the core keys the source's chart reads, by its helm/core-keys.yaml: a list of paths. They render
// beside core's from the same values file, so the generated values carry core's default and the deployment's own win.
func readCoreKeys(root string) ([]string, error) {
	file := filepath.Join(root, "helm", "core-keys.yaml")
	raw, err := readRegular(root, file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	if err := yaml.Unmarshal(raw, &paths); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	for _, p := range paths {
		if i := slices.IndexFunc(builtPaths, func(b string) bool { return holdsPath(b, p) || holdsPath(p, b) }); i >= 0 {
			return nil, fmt.Errorf("%s names %s, but the build writes %s itself", file, p, builtPaths[i])
		}
	}
	return paths, nil
}

// readCoreFacts reads core's chart defaults: the module ids it compiles in and the keys the sources' charts read.
func readCoreFacts(w workdir, f *deployFacts, selected, keys []string) error {
	file := filepath.Join(w.core(), "helm", "poseidon", "values.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var defaults map[string]any
	if err := yaml.Unmarshal(raw, &defaults); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	var errs []error
	f.CoreKeys = map[string]any{}
	for _, k := range keys {
		v, ok := lookupPath(defaults, k)
		if !ok {
			errs = append(errs, fmt.Errorf("%s has no %s, which a source's helm/core-keys.yaml names", file, k))
			continue
		}
		covered := func(o string) bool { return o != k && holdsPath(o, k) }
		if !slices.ContainsFunc(keys, covered) {
			f.CoreKeys[k] = v
		}
	}
	core, _ := lookupPath(defaults, "modules.compiled")
	ids, _ := core.([]any)
	if len(ids) == 0 {
		errs = append(errs, fmt.Errorf("%s lists no modules.compiled", file))
	}
	f.Compiled = slices.Clone(selected)
	for _, id := range ids {
		f.Compiled = append(f.Compiled, fmt.Sprint(id))
	}
	slices.Sort(f.Compiled)
	f.Compiled = slices.Compact(f.Compiled)
	return errors.Join(errs...)
}

func lookupPath(m map[string]any, path string) (any, bool) {
	var cur any = m
	for part := range strings.SplitSeq(path, ".") {
		next, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = next[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func setPath(m map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	for _, part := range parts[:len(parts)-1] {
		next, ok := m[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[part] = next
		}
		m = next
	}
	m[parts[len(parts)-1]] = v
}

// deletePath removes path and every map it leaves empty.
func deletePath(m map[string]any, path string) {
	parts := strings.SplitN(path, ".", 2)
	if len(parts) == 1 {
		delete(m, path)
		return
	}
	if next, ok := m[parts[0]].(map[string]any); ok {
		deletePath(next, parts[1])
		if len(next) == 0 {
			delete(m, parts[0])
		}
	}
}

// readDeployFacts reads every selected module's hooks.yaml and the one sidebar/org.rules a source may ship.
func readDeployFacts(c Config, w workdir) (deployFacts, error) {
	f := deployFacts{Hooks: map[string]string{}, Settings: map[string]any{}}
	var selected, keys []string
	for _, s := range c.Sources {
		selected = append(selected, s.Modules...)
		more, err := readCoreKeys(w.modRoot(s))
		if err != nil {
			return f, err
		}
		keys = append(keys, more...)
	}
	if err := readCoreFacts(w, &f, selected, keys); err != nil {
		return f, err
	}
	var rulesFrom string
	for _, s := range c.Sources {
		root := w.modRoot(s)
		for _, id := range s.Modules {
			raw, err := readRegular(root, filepath.Join(root, "modules", id, "hooks.yaml"))
			switch {
			case err == nil && len(bytes.TrimSpace(raw)) > 0:
				f.Hooks[id] = string(raw)
			case err == nil:
			case !errors.Is(err, fs.ErrNotExist):
				return f, err
			}
		}
		settings := filepath.Join(root, "helm", "module-settings.yaml")
		if err := readSettingsFile(root, settings, s.Modules, f.Settings); err != nil {
			return f, err
		}
		raw, err := readRegular(root, filepath.Join(root, "sidebar", "org.rules"))
		switch {
		case err == nil && rulesFrom != "":
			return f, fmt.Errorf("%s and %s both ship sidebar/org.rules; a deployment has one org layer", rulesFrom, root)
		case err == nil:
			f.OrgRules, rulesFrom = string(raw), root
		case !errors.Is(err, fs.ErrNotExist):
			return f, err
		}
	}
	return f, nil
}

// readSettingsFile adds the entries of the modules ids name in a module-settings.yaml under root, if there is one.
func readSettingsFile(root, file string, ids []string, into map[string]any) error {
	raw, err := readRegular(root, file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var all map[string]map[string]any
	if err := yaml.Unmarshal(raw, &all); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	for _, id := range ids {
		if len(all[id]) > 0 {
			into[id] = all[id]
		}
	}
	return nil
}

// checkModuleSettings refuses compiled manifests that declare other settings than the chart will render: what the
// sources' helm/module-settings.yaml say, and for a core module, which compose.Gateway may have replaced, core's chart.
func checkModuleSettings(w workdir, r probeReport, facts deployFacts) error {
	var core []string
	for _, m := range r.Modules {
		if m.Core {
			core = append(core, m.ID)
		}
	}
	rendered := maps.Clone(facts.Settings)
	file := filepath.Join(w.core(), "helm", "poseidon", "files", "module-settings.yaml")
	if err := readSettingsFile(w.core(), file, core, rendered); err != nil {
		return err
	}
	var errs []error
	for _, m := range r.Modules {
		want, _ := m.Settings.(map[string]any)
		have, _ := rendered[m.ID].(map[string]any)
		if len(want)+len(have) > 0 && !reflect.DeepEqual(toTree(want), toTree(have)) {
			errs = append(errs, fmt.Errorf("%s: its Manifest.Settings declare other Helm settings than its "+
				"module-settings.yaml "+
				"lists; regenerate that with go test -update-module-settings", m.ID))
		}
	}
	return errors.Join(errs...)
}

// readRegular reads a file under root that must resolve inside root, links followed, so a source cannot copy a
// runner's file into the values.
func readRegular(root, path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	top, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(top, real)
	if !st.Mode().IsRegular() || err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil, fmt.Errorf("%s is not a regular file inside %s", path, root)
	}
	return os.ReadFile(path)
}

// renderValues is poseidon.values.yaml: the build's image refs, the vessel facts the chart hands the operator for
// every selected module (core's chart already carries core's), their hooks.yaml and the org's sidebar rules. A
// release-mode build names no tags: the deployment pins the release tag, and the chart must be that release's.
func renderValues(c Config, tag string, im Images, r probeReport, facts deployFacts) []byte {
	var v chartValues
	if c.Tag == tagRelease {
		tag = ""
		v.Global.RequireChartTag = true
	} else {
		v.Global.ImageTag = c.Core.Version
	}
	v.Images.Gateway = repoTag{c.image(imageGateway), tag}
	if im.Operator || c.Tag == tagRelease {
		v.Images.Operator = repoTag{c.image(imageOperator), tag}
	} else {
		v.Images.Operator = repoTag{c.CoreImages + imageOperator, c.Core.Version}
	}
	v.Images.Platform = repoTag{c.image(imagePlatform), tag}
	v.Images.Modules = repoTag{Repository: c.image(imageModule + "{id}")}
	module := func(id string) chartModule {
		if v.Modules == nil {
			v.Modules = map[string]chartModule{}
		}
		return v.Modules[id]
	}
	for _, m := range vesselModules(r) {
		if m.Core {
			continue
		}
		cm := module(m.ID)
		cm.VesselImage = true
		for _, e := range *m.Vessel {
			cm.VesselExposures = append(cm.VesselExposures, chartExposure{e.Name, e.Port, !e.Public})
		}
		v.Modules[m.ID] = cm
	}
	for id, hooks := range facts.Hooks {
		cm := module(id)
		cm.HooksTemplate = hooks
		v.Modules[id] = cm
	}
	if facts.OrgRules != "" {
		v.Gateway = &struct {
			Sidebar struct {
				OrgRules string `yaml:"orgRules"`
			} `yaml:"sidebar"`
		}{}
		v.Gateway.Sidebar.OrgRules = facts.OrgRules
	}
	tree := toTree(v)
	for p, v := range facts.CoreKeys {
		setPath(tree, p, v)
	}
	setPath(tree, "modules.compiled", facts.Compiled)
	setPath(tree, "modules.requires", requirements(r))
	if len(facts.Settings) > 0 {
		setPath(tree, "modules.settings", facts.Settings)
	}
	return encodeValues(tree)
}

// encodeValues is the one way a values tree is written.
func encodeValues(tree map[string]any) []byte {
	var b bytes.Buffer
	b.WriteString("# Generated by poseidon-build from poseidon.yaml; never edit. List it before your own values.\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	_ = enc.Encode(tree)
	return b.Bytes()
}

// requirements is modules.requires: every compiled-in module that requires others, core's own included.
func requirements(r probeReport) map[string][]string {
	out := map[string][]string{}
	for _, m := range r.Modules {
		if len(m.Requires) > 0 {
			out[m.ID] = m.Requires
		}
	}
	return out
}

// checkRequirements refuses a modules.requires of a module the build does not compile in. What each one requires only
// its code says, which adopt-values never runs; it may be a module left out, while the one requiring it stays off.
func checkRequirements(candidate string, tree map[string]any, compiled []string) error {
	raw, _ := lookupPath(tree, "modules.requires")
	requires, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%s lacks modules.requires", candidate)
	}
	for id, v := range requires {
		ids, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s: modules.requires.%s is not a list", candidate, id)
		}
		if !slices.Contains(compiled, id) {
			return fmt.Errorf("%s: modules.requires names %s, which no source compiles in", candidate, id)
		}
		for _, req := range ids {
			if s, _ := req.(string); !moduleID.MatchString(s) {
				return fmt.Errorf("%s: modules.requires.%s names %v, not a module id", candidate, id, req)
			}
		}
	}
	return nil
}

// toTree is v as the generic map the YAML decoder makes of it.
func toTree(v any) map[string]any {
	raw, _ := yaml.Marshal(v)
	tree := map[string]any{}
	_ = yaml.Unmarshal(raw, &tree)
	return tree
}

// readPresets are the modules each modules.preset switches on, from core's chart.
func readPresets(w workdir) (map[string][]string, error) {
	raw, err := os.ReadFile(filepath.Join(w.core(), "helm", "poseidon", "files", "presets.yaml"))
	if err != nil {
		return nil, err
	}
	var presets map[string][]string
	return presets, yaml.Unmarshal(raw, &presets)
}

// checkEnabled reads a deployment's values file and refuses an enabled id no module compiled in has, or one whose
// Requires is off: the gateway would only log the first and switch the second off.
func checkEnabled(file string, r probeReport, presets map[string][]string) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var v struct {
		Modules map[string]yaml.Node `yaml:"modules"`
	}
	if err := yaml.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	on := map[string]bool{}
	if p, ok := v.Modules["preset"]; ok {
		for _, id := range presets[p.Value] {
			on[id] = true
		}
	}
	for id, n := range v.Modules {
		var m struct {
			Enabled *bool `yaml:"enabled"`
		}
		if slices.Contains(chartKeys, id) || n.Decode(&m) != nil || m.Enabled == nil {
			continue
		}
		on[id] = *m.Enabled
	}
	compiled := map[string]probeModule{}
	for _, m := range r.Modules {
		compiled[m.ID] = m
	}
	var errs []error
	ids := make([]string, 0, len(on))
	for id := range on {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if !on[id] {
			continue
		}
		m, ok := compiled[id]
		if !ok {
			errs = append(errs, fmt.Errorf("%s enables %s, which no source compiles in", file, id))
			continue
		}
		for _, req := range m.Requires {
			if !on[req] {
				errs = append(errs, fmt.Errorf("%s enables %s, which requires %s; enable it too", file, id, req))
			}
		}
	}
	return errors.Join(errs...)
}

// checkCoreFacts refuses a candidate whose modules.compiled, modules.requires, modules.settings or core keys differ
// from what core's chart and the sources say, and returns the rest of it for the strict decode.
func checkCoreFacts(candidate string, raw []byte, facts deployFacts) ([]byte, error) {
	var docs []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var d map[string]any
		if err := dec.Decode(&d); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", candidate, err)
		}
		docs = append(docs, d)
	}
	if len(docs) != 1 {
		return nil, fmt.Errorf("%s holds %d YAML documents, want one", candidate, len(docs))
	}
	tree := docs[0]
	want := toTree(map[string]any{"modules": map[string]any{"compiled": facts.Compiled}})
	got, _ := lookupPath(tree, "modules.compiled")
	if !reflect.DeepEqual(got, want["modules"].(map[string]any)["compiled"]) {
		return nil, fmt.Errorf("%s: modules.compiled is not core's and the selected modules' ids", candidate)
	}
	if err := checkRequirements(candidate, tree, facts.Compiled); err != nil {
		return nil, err
	}
	settings, ok := lookupPath(tree, "modules.settings")
	if want := toTree(facts.Settings); ok != (len(want) > 0) || ok && !reflect.DeepEqual(settings, any(want)) {
		return nil, fmt.Errorf("%s: modules.settings is not the sources' helm/module-settings.yaml", candidate)
	}
	deletePath(tree, "modules.settings")
	deletePath(tree, "modules.requires")
	deletePath(tree, "modules.compiled")
	for p, want := range facts.CoreKeys {
		if got, ok := lookupPath(tree, p); !ok || !reflect.DeepEqual(want, got) {
			return nil, fmt.Errorf("%s: %s is not core's chart default", candidate, p)
		}
		deletePath(tree, p)
	}
	return yaml.Marshal(tree)
}

// adoptValues writes a values file build regenerated into the deployment, after checking it names only this
// build's images and carries exactly the sources' hooks.yaml and sidebar rules: the file comes from the job that
// ran the sources' code, so every fact a file holds is read again from the sources it came from.
func adoptValues(c Config, w workdir, candidate, valuesFile string) error {
	raw, err := os.ReadFile(candidate)
	if err != nil {
		return err
	}
	facts, err := readDeployFacts(c, w)
	if err != nil {
		return err
	}
	rest, err := checkCoreFacts(candidate, raw, facts)
	if err != nil {
		return err
	}
	var v chartValues
	dec := yaml.NewDecoder(bytes.NewReader(rest))
	dec.KnownFields(true)
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("%s: %w", candidate, err)
	}
	tag := buildTag(c)
	wantImageTag := c.Core.Version
	if c.Tag == tagRelease {
		tag, wantImageTag = "", ""
	}
	ours := func(r repoTag, name string) bool { return r.Repository == c.image(name) && r.Tag == tag }
	core := c.Tag != tagRelease && v.Images.Operator == repoTag{c.CoreImages + imageOperator, c.Core.Version}
	modules := repoTag{Repository: c.image(imageModule + "{id}")}
	switch {
	case v.Global.ImageTag != wantImageTag, v.Global.RequireChartTag != (c.Tag == tagRelease),
		!ours(v.Images.Gateway, imageGateway), !ours(v.Images.Platform, imagePlatform),
		!core && !ours(v.Images.Operator, imageOperator), v.Images.Modules != modules:
		return fmt.Errorf("%s names images this build does not make", candidate)
	}
	selected := map[string]bool{}
	for _, s := range c.Sources {
		for _, id := range s.Modules {
			selected[id] = true
		}
	}
	for id, m := range v.Modules {
		switch {
		case !moduleID.MatchString(id):
			return fmt.Errorf("%s names module %q", candidate, id)
		case !selected[id]:
			return fmt.Errorf("%s describes module %s, which poseidon.yaml does not select", candidate, id)
		case m.HooksTemplate != facts.Hooks[id]:
			return fmt.Errorf("%s: modules.%s.hooksTemplate is not that module's hooks.yaml", candidate, id)
		}
	}
	for id := range facts.Hooks {
		if v.Modules[id].HooksTemplate == "" {
			return fmt.Errorf("%s lacks module %s's hooks.yaml", candidate, id)
		}
	}
	rules := ""
	if v.Gateway != nil {
		rules = v.Gateway.Sidebar.OrgRules
	}
	if rules != facts.OrgRules {
		return fmt.Errorf("%s: gateway.sidebar.orgRules is not the sources' sidebar/org.rules", candidate)
	}
	// Helm reads a merge key otherwise than the checks above did, so only the text build writes for these values passes.
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil || !bytes.Equal(raw, encodeValues(tree)) {
		return fmt.Errorf("%s is not written as build writes it", candidate)
	}
	if err := os.MkdirAll(filepath.Dir(valuesFile), 0o755); err != nil {
		return err
	}
	return os.WriteFile(valuesFile, raw, 0o644)
}
