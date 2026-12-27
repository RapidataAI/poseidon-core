// Command gen-module-schema prints the hook keys core's chart reads under every modules.<id>: "definitions" has each
// hook's draft-07 schema, "properties" a $ref to it. A chart that ships modules copies the definitions once into its
// values schema and the properties into each module block it closes.
// With -settings <helm/module-settings.yaml> it also prints "modules": per id, the properties its settings declare. A
// chart lays its own, narrower or additional keys over them and closes the objects.
// With -helpers it prints the template helpers such a chart shares with core's, for a file of its templates/.
// With -helm it prints helm/poseidon/templates/_hookschema.tpl, which checks a rendered hooksTemplate against them.
package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

type schema = map[string]any

const (
	kEnv   = "env"
	kType  = "type"
	kProps = "properties"
	kName  = "name"
	kReq   = "required"
	tObj   = "object"
	tStr   = "string"
	tList  = "array"
	tNull  = "null"
	kMatch = "pattern"
)

func typed(t any) schema { return schema{kType: t} }

func list(items schema) schema { return schema{kType: tList, "items": items} }

func nullableList(items schema) schema {
	return schema{kType: []string{tList, tNull}, "items": items}
}

func object(required ...string) schema {
	s := typed(tObj)
	if len(required) > 0 {
		s[kReq] = required
	}
	return s
}

func closed(props schema, required ...string) schema {
	s := object(required...)
	s["additionalProperties"] = false
	s[kProps] = props
	return s
}

// hookSchemas returns a fresh copy on each call, so callers may change what they get.
func hookSchemas() map[string]schema {
	str := typed(tStr)
	nonEmpty := schema{kType: tStr, "minLength": 1}
	envVar, envSource := envEntry(), envFromEntry()
	path := schema{kType: tStr, kMatch: `^/[^?#\s]+$`}
	return map[string]schema{
		"enabled": typed([]string{"boolean", "null"}),
		"env":     nullableList(envVar),
		"envFrom": nullableList(envSource),
		"volumes": list(schema{
			kType: tObj, kReq: []string{kName}, "additionalProperties": false,
			"minProperties": 2, "maxProperties": 2,
			kProps: schema{kName: nonEmpty, "secret": object(), "configMap": object(), "projected": object(),
				"emptyDir": object()},
		}),
		"volumeMounts": list(object(kName, "mountPath")),
		"connectors": list(closed(schema{
			kName:          nonEmpty,
			"binary":       nonEmpty,
			"capabilities": list(str),
			"tokenEnvKey":  str,
			"stripEnvKeys": list(str),
			"configMap":    str,
			"mountPath":    str,
		}, kName, "binary")),
		"externalPaths": list(path),
		"init": closed(schema{
			"command":   schema{kType: "array", "minItems": 1, "items": str},
			kEnv:        list(envVar),
			"envFrom":   list(envSource),
			"resources": typed(tObj),
		}, "command"),
		"externalExactPaths": list(path),
		"vesselImage":        typed("boolean"),
		"vesselExposures":    list(exposure()),
		"sessionExtraEgress": list(schema{
			kType: tObj,
			kReq:  []string{"to"},
			kProps: schema{
				"to": schema{kType: "array", "minItems": 1, "items": schema{kType: tObj, "minProperties": 1}},
			},
		}),
		"vessel":        closed(schema{kEnv: list(envVar)}),
		"operator":      closed(schema{kEnv: list(envVar), "envFrom": list(envSource)}),
		"hooksTemplate": typed(tStr),
	}
}

// hookFragment is what a chart copies: the hooks once, and each module block's references to them.
func hookFragment() schema {
	definitions, refs := hookSchemas(), schema{}
	for key := range definitions {
		refs[key] = schema{"$ref": "#/definitions/" + key}
	}
	return schema{"definitions": definitions, kProps: refs}
}

// envEntry is a Kubernetes EnvVar: a name with a value or one source of it, so a misspelt key fails the render
// instead of leaving the variable empty.
func envEntry() schema {
	str, boolean := typed(tStr), typed("boolean")
	nonEmpty := schema{kType: tStr, "minLength": 1}
	keyRef := closed(schema{kName: nonEmpty, "key": nonEmpty, "optional": boolean}, kName, "key")
	from := closed(schema{
		"secretKeyRef":     keyRef,
		"configMapKeyRef":  keyRef,
		"fieldRef":         closed(schema{"apiVersion": str, "fieldPath": nonEmpty}, "fieldPath"),
		"resourceFieldRef": closed(schema{"containerName": str, "resource": nonEmpty, "divisor": str}, "resource"),
	})
	from["minProperties"], from["maxProperties"] = 1, 1
	s := closed(schema{kName: nonEmpty, "value": str, "valueFrom": from}, kName)
	s["maxProperties"] = 2
	return s
}

// envFromEntry is a Kubernetes EnvFromSource.
func envFromEntry() schema {
	ref := closed(schema{kName: schema{kType: tStr, "minLength": 1}, "optional": typed("boolean")}, kName)
	s := closed(schema{"prefix": typed(tStr), "configMapRef": ref, "secretRef": ref})
	s["oneOf"] = []schema{{kReq: []string{"configMapRef"}}, {kReq: []string{"secretRef"}}}
	return s
}

// pairedExposures are reserved ports a module may expose only under the one name the session pod routes to them.
var pairedExposures = map[int32]string{8930: "recording", 8931: "code"}

// exposure mirrors the Vessel CRD's exposedPorts rules (api/v1alpha1/vessel_types.go), so a module's
// vesselExposures fails the render instead of every vessel spawn.
func exposure() schema {
	var refusedPorts []int32
	for _, p := range poseidonv1alpha1.ReservedExposurePorts() {
		if _, paired := pairedExposures[p]; !paired {
			refusedPorts = append(refusedPorts, p)
		}
	}
	refusedNames := slices.DeleteFunc(poseidonv1alpha1.ReservedExposureNames(), func(n string) bool {
		return slices.Contains(slices.Collect(maps.Values(pairedExposures)), n)
	})
	item := closed(schema{
		kName: schema{kType: tStr, "pattern": `^[a-z]([-a-z0-9]{0,14}[a-z0-9])?$`,
			"not": schema{"anyOf": []schema{{"enum": refusedNames}, {"pattern": `^(ves|session|node|t|cli)-`}}}},
		"port": schema{kType: "integer", "minimum": 1024, "maximum": 65535, "not": schema{"enum": refusedPorts}},
		"sso":  typed("boolean"),
	}, kName, "port")
	is := func(key string, v any) schema { return schema{kProps: schema{key: schema{"const": v}}} }
	ports := []int32{8930, 8931}
	pairs := make([]schema, 0, 2*len(ports))
	for _, port := range ports {
		name := pairedExposures[port]
		then := is("port", port)
		if name == "code" {
			then[kProps].(schema)["sso"] = schema{"const": true}
		}
		pairs = append(pairs, schema{"if": is("port", port), "then": is(kName, name)},
			schema{"if": is(kName, name), "then": then})
	}
	item["allOf"] = pairs
	return item
}

// renderedHooks are the keys a module's hooks.yaml may render: the hooks themselves, never its switch,
// its vessel image or another template.
var renderedHooks = []string{
	kEnv, "envFrom", "volumes", "volumeMounts", "connectors", "externalPaths", "externalExactPaths",
	"sessionExtraEgress", "vessel", "operator", "init",
}

// renderedHooksSchema is what core's chart checks a rendered hooksTemplate against.
func renderedHooksSchema() schema {
	hooks := hookSchemas()
	props := schema{}
	for _, k := range renderedHooks {
		props[k] = hooks[k]
	}
	return closed(props)
}

// checkedKeywords are the schema keywords poseidon.checkHooks enforces; a schema using any other is refused.
var checkedKeywords = []string{
	kType, kProps, kReq, "additionalProperties", "items", "minItems", "minProperties", "maxProperties",
	"minLength", "pattern", "minimum", "maximum", "oneOf",
}

func checkKeywords(s schema, at string) error {
	for k, v := range s {
		if !slices.Contains(checkedKeywords, k) {
			return fmt.Errorf("%s: poseidon.checkHooks cannot check %q", at, k)
		}
		if k == "additionalProperties" && v != false {
			return fmt.Errorf("%s: additionalProperties is checked only as false", at)
		}
		if alts, ok := v.([]schema); k == "oneOf" && (!ok || slices.ContainsFunc(alts, func(a schema) bool {
			keys, _ := a[kReq].([]string)
			return len(a) != 1 || len(keys) != 1
		})) {
			return fmt.Errorf("%s: oneOf is checked only as one of several required keys", at)
		}
	}
	if items, ok := s["items"].(schema); ok {
		if err := checkKeywords(items, at+"[]"); err != nil {
			return err
		}
	}
	props, _ := s[kProps].(schema)
	for k, p := range props {
		if err := checkKeywords(p.(schema), at+"."+k); err != nil {
			return err
		}
	}
	return nil
}

// helmChecker is _hookschema.tpl: the rendered-hook schema and a walker that fails the render on a mismatch.
func helmChecker() (string, error) {
	s := renderedHooksSchema()
	if err := checkKeywords(s, "hooks"); err != nil {
		return "", err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return strings.Replace(checkerTemplate, "SCHEMA", string(raw), 1), nil
}

// checkerTemplate is _hookschema.tpl with SCHEMA where the rendered-hook schema goes.
//
//go:embed checker.tpl
var checkerTemplate string

func printFragment(settings string) (string, error) {
	fragment := hookFragment()
	if settings != "" {
		modules, err := readModuleProperties(settings)
		if err != nil {
			return "", err
		}
		fragment["modules"] = modules
	}
	raw, err := json.MarshalIndent(fragment, "", "  ")
	return string(raw) + "\n", err
}

// readSharedHelpers is core's own templates/_shared.tpl, from the core the Go module in the working directory pins.
func readSharedHelpers() (string, error) {
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/RapidataAI/poseidon-core").Output()
	if err != nil {
		return "", fmt.Errorf("find core's module: %w", err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "helm", "poseidon", "templates", "_shared.tpl"))
	return string(raw), err
}

func main() {
	asHelm := flag.Bool("helm", false, "print helm/poseidon/templates/_hookschema.tpl instead of the hook schemas")
	helpers := flag.Bool("helpers", false, "print the template helpers a chart beside core's shares with it")
	settings := flag.String("settings", "", "also print the properties of each module in this module-settings.yaml")
	flag.Parse()
	var out string
	var err error
	switch {
	case *asHelm:
		out, err = helmChecker()
	case *helpers:
		out, err = readSharedHelpers()
	default:
		out, err = printFragment(*settings)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Print(out)
}
