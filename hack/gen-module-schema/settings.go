package main

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// goDuration matches what time.ParseDuration takes, and the empty string, which renders nothing.
const goDuration = `^\s*([-+]?(0|(([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+))?\s*$`

// readModuleProperties is each module's own values as a module-settings.yaml declares them: id → the properties of
// its block.
func readModuleProperties(file string) (map[string]schema, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var settings map[string]map[string]moduleapi.HelmSetting
	if err := yaml.UnmarshalStrict(raw, &settings); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	out := map[string]schema{}
	for id, vars := range settings {
		props := schema{}
		for _, env := range slices.Sorted(maps.Keys(vars)) {
			if err := addSetting(props, vars[env]); err != nil {
				return nil, fmt.Errorf("%s: %s of module %s: %w", file, env, id, err)
			}
		}
		for key := range hookSchemas() {
			if _, taken := props[key]; taken {
				return nil, fmt.Errorf("%s: module %s names %s, one of core's hook keys", file, id, key)
			}
		}
		out[id] = props
	}
	return out, nil
}

func addSetting(props schema, s moduleapi.HelmSetting) error {
	if s.SecretRef == nil {
		value, err := settingSchema(s)
		if err != nil {
			return err
		}
		return addProperty(props, s.Path, value)
	}
	name := schema{kType: []string{tStr, tNull}}
	if err := addProperty(props, s.SecretRef.Name, name); err != nil || s.SecretRef.KeyPath == "" {
		return err
	}
	return addProperty(props, s.SecretRef.KeyPath, name)
}

// addProperty puts value at a dotted path. The objects on the way stay open: the chart that ships the module closes
// them once it has added its own keys.
func addProperty(props schema, path string, value schema) error {
	parts := strings.Split(path, ".")
	for i, part := range parts {
		have, ok := props[part].(schema)
		if i == len(parts)-1 {
			if ok && !reflect.DeepEqual(have, value) {
				return fmt.Errorf("%s has two shapes", path)
			}
			props[part] = value
			return nil
		}
		if !ok {
			have = schema{kType: tObj, kProps: schema{}}
			props[part] = have
		}
		next, isObject := have[kProps].(schema)
		if !isObject {
			return fmt.Errorf("%s is a value and holds %s", strings.Join(parts[:i+1], "."), path)
		}
		props = next
	}
	return nil
}

// settingSchema admits what core's chart renders for the kind. The gateway checks the rest: a duration's bounds, a
// URL's form and how many entries a comma-separated list has.
func settingSchema(s moduleapi.HelmSetting) (schema, error) {
	switch s.Kind {
	case moduleapi.SettingString, moduleapi.SettingURL:
		return schema{kType: []string{tStr, tNull}}, nil
	case moduleapi.SettingDuration:
		return schema{kType: []string{tStr, tNull}, kMatch: goDuration}, nil
	case moduleapi.SettingBool:
		return schema{kType: []string{"boolean", tNull}}, nil
	case moduleapi.SettingJSON:
		return schema{kType: []string{tObj, tList, tNull}}, nil
	case moduleapi.SettingInt:
		out := schema{kType: []string{"integer", tNull}}
		return out, addBounds(out, "minimum", s.Min, "maximum", s.Max)
	case moduleapi.SettingList:
		out := schema{kType: []string{tList, tStr, tNull}, "items": typed(tStr)}
		return out, addBounds(out, "maxItems", s.Max)
	}
	return nil, fmt.Errorf("unknown kind %q", s.Kind)
}

// addBounds sets each keyword to the whole number beside it, skipping an empty one.
func addBounds(s schema, pairs ...string) error {
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			continue
		}
		n, err := strconv.Atoi(pairs[i+1])
		if err != nil {
			return err
		}
		s[pairs[i]] = n
	}
	return nil
}
