package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

// probeReport is what the generated probe prints.
type probeReport struct {
	Modules []probeModule `json:"modules"`
	// Selected are the Manifest ids of the selected modules' New(), in poseidon.yaml's order.
	Selected []string          `json:"selected"`
	Adapters map[string]string `json:"adapters"`
	Check    string            `json:"check"`
	Install  string            `json:"install"`
}

type probeModule struct {
	ID        string      `json:"id"`
	Core      bool        `json:"core"`
	Requires  []string    `json:"requires"`
	Vessel    *[]exposure `json:"vessel"`
	Harnesses []string    `json:"harnesses"`
	Settings  any         `json:"settings"`
}

type exposure struct {
	Name   string `json:"name"`
	Port   int32  `json:"port"`
	Public bool   `json:"public"`
}

func parseProbe(out []byte) (probeReport, error) {
	var r probeReport
	if err := json.Unmarshal(out, &r); err != nil {
		return r, fmt.Errorf("probe printed no report: %w", err)
	}
	return r, nil
}

// maxVesselModuleID is the longest module id the Vessel CRD's spec.moduleImages admits.
const maxVesselModuleID = 40

// checkProbe refuses a module set the gateway, the operator or the chart would refuse, or one whose parts
// disagree with its manifest.
func checkProbe(r probeReport, sel []selected) error {
	var errs []error
	if r.Check != "" {
		errs = append(errs, fmt.Errorf("the gateway would refuse this module set: %s", r.Check))
	}
	if r.Install != "" {
		errs = append(errs, fmt.Errorf("the operator would refuse these harnesses: %s", r.Install))
	}
	byID := map[string]probeModule{}
	for _, m := range r.Modules {
		byID[m.ID] = m
	}
	if len(r.Selected) != len(sel) {
		return errors.Join(append(errs,
			fmt.Errorf("the probe reports %d selected modules, not %d", len(r.Selected), len(sel)))...)
	}
	for i, s := range sel {
		m := byID[s.ID]
		switch {
		case r.Selected[i] != s.ID:
			errs = append(errs, fmt.Errorf("modules/%s declares id %q; the directory and Manifest.ID must agree",
				s.ID, r.Selected[i]))
			continue
		case m.Vessel != nil && !s.Image && !s.Packs:
			errs = append(errs, fmt.Errorf("%s declares a vessel part but has neither image/Dockerfile nor packs/modules/%s",
				s.ID, s.ID))
		case m.Vessel == nil && s.Image:
			errs = append(errs, fmt.Errorf("%s has an image/Dockerfile but declares no vessel part (Manifest.Vessel)", s.ID))
		case m.Vessel != nil && len(s.ID) > maxVesselModuleID:
			errs = append(errs, fmt.Errorf("%s: a module with a vessel image takes an id of at most %d characters",
				s.ID, maxVesselModuleID))
		}
		switch {
		case len(m.Harnesses) > 0 && !s.Operator:
			errs = append(errs, fmt.Errorf("%s declares harness %v but has no operator/ package with New()", s.ID, m.Harnesses))
		case s.Operator && len(m.Harnesses) != 1:
			errs = append(errs, fmt.Errorf("%s has an operator/ package, so it declares exactly one harness (it declares %v)",
				s.ID, m.Harnesses))
		case s.Operator && r.Adapters[s.ID] != m.Harnesses[0]:
			errs = append(errs, fmt.Errorf("%s: operator.New() drives %q, but the manifest declares harness %q",
				s.ID, r.Adapters[s.ID], m.Harnesses[0]))
		}
	}
	return errors.Join(errs...)
}

// checkVersions refuses a source that needs a newer core, or a newer release of another selected source,
// than the build compiles in: replace would hand it the older code without a word.
func checkVersions(core goModule, coreVersion string, sources []goModule, refs []string) error {
	known := map[string]string{core.Path: coreVersion}
	for i, s := range sources {
		if semver.IsValid(refs[i]) {
			known[s.Path] = refs[i]
		}
	}
	var errs []error
	for _, s := range sources {
		for dep, need := range s.Requires {
			have, ok := known[dep]
			if ok && semver.Compare(need, have) > 0 {
				errs = append(errs, fmt.Errorf("%s requires %s %s, but the build compiles in %s", s.Path, dep, need, have))
			}
		}
	}
	return errors.Join(errs...)
}

// checkLocalPins refuses a local source whose go.mod requires core, or another source, at a version other than
// poseidon.yaml's: the deployment's own tests would run against one version and its release against another.
func checkLocalPins(local goModule, corePath, coreVersion string, sources []goModule, refs []string) error {
	want := map[string]string{corePath: coreVersion}
	for i, s := range sources {
		if semver.IsValid(refs[i]) {
			want[s.Path] = refs[i]
		}
	}
	var errs []error
	for dep, have := range local.Requires {
		if v, ok := want[dep]; ok && semver.Canonical(v) != semver.Canonical(have) {
			errs = append(errs, fmt.Errorf("%s/go.mod requires %s %s, but poseidon.yaml compiles in %s: go get %s@%s",
				local.Dir, dep, have, v, dep, v))
		}
	}
	return errors.Join(errs...)
}

// vesselModules are every compiled-in module with a vessel part, in id order.
func vesselModules(r probeReport) []probeModule {
	var out []probeModule
	for _, m := range r.Modules {
		if m.Vessel != nil {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b probeModule) int { return strings.Compare(a.ID, b.ID) })
	return out
}
