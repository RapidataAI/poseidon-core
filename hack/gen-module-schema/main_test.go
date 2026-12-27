package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// TestCoreSchemaCarriesTheHooks: core's own schema has exactly the definitions this command prints, and every module
// block, and the entry for any other id, refers to them.
func TestCoreSchemaCarriesTheHooks(t *testing.T) {
	raw, err := os.ReadFile("../../helm/poseidon/values.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var chart struct {
		Definitions map[string]any `json:"definitions"`
		Properties  struct {
			Vessel struct {
				Properties map[string]any `json:"properties"`
			} `json:"vessel"`
			Modules struct {
				PropertyNames struct {
					Pattern   string `json:"pattern"`
					MaxLength int    `json:"maxLength"`
				} `json:"propertyNames"`
				Properties           map[string]map[string]any `json:"properties"`
				AdditionalProperties map[string]any            `json:"additionalProperties"`
			} `json:"modules"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &chart); err != nil {
		t.Fatal(err)
	}
	var fragment struct {
		Definitions, Properties map[string]any
	}
	out, _ := json.Marshal(hookFragment())
	if err := json.Unmarshal(out, &fragment); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(chart.Definitions, fragment.Definitions) {
		t.Error("definitions differ from the ones gen-module-schema prints")
	}
	hooks := fragment.Properties
	blocks := map[string]map[string]any{"modules.<any id>": chart.Properties.Modules.AdditionalProperties}
	for id, block := range chart.Properties.Modules.Properties {
		if id == "preset" || id == "compiled" || id == "requires" || id == "settings" {
			continue
		}
		if block["additionalProperties"] != false {
			t.Errorf("modules.%s is open: close it with additionalProperties: false", id)
		}
		blocks["modules."+id] = block
	}
	names := regexp.MustCompile(chart.Properties.Modules.PropertyNames.Pattern)
	for _, id := range []string{"dump", "write-runs", "a1", "Board", "a_b", "-a", "a-", "a--b", strings.Repeat("a", 64)} {
		schemaOK := names.MatchString(id) && len(id) <= chart.Properties.Modules.PropertyNames.MaxLength
		manifestOK := moduleapi.Manifest{ID: id, Title: "t", Owners: []string{"@o"}}.Validate() == nil
		if schemaOK != manifestOK {
			t.Errorf("modules key %q: schema accepts = %v, moduleapi accepts = %v", id, schemaOK, manifestOK)
		}
	}
	if !reflect.DeepEqual(chart.Properties.Vessel.Properties["connectors"], hooks["connectors"]) {
		t.Error("vessel.connectors differs from the connectors hook schema gen-module-schema prints")
	}
	for path, block := range blocks {
		props, _ := block["properties"].(map[string]any)
		for key, want := range hooks {
			if !reflect.DeepEqual(props[key], want) {
				t.Errorf("%s.%s differs from the hook schema gen-module-schema prints", path, key)
			}
		}
	}
}

func TestSettingProperties(t *testing.T) {
	pattern := regexp.MustCompile(goDuration)
	for _, v := range []string{"", "0", "1h30m", "1.5h", ".5s", "5.s", "-1m", " 30m ", "3µs", "30", "h", "1h 30m", "never"} {
		_, err := time.ParseDuration(strings.TrimSpace(v))
		if want := err == nil || v == ""; pattern.MatchString(v) != want {
			t.Errorf("the duration pattern admits %q: %v, and Go: %v", v, !want, want)
		}
	}
	for _, tc := range []struct{ name, settings, want string }{
		{"kinds, bounds and Secret names", `
a:
  MAX: {path: quotas.max, kind: int, min: "0", max: "9"}
  LIST: {path: quotas.names, kind: list, max: "2"}
  JSON: {path: tolerations, kind: json}
  USER: {kind: string, secretRef: {name: secretName, key: user}}
  TOKEN: {kind: string, secretRef: {name: secretName, keyPath: tokenKey}}`,
			`{"a":{"quotas":{"properties":{"max":{"maximum":9,"minimum":0,"type":["integer","null"]},` +
				`"names":{"items":{"type":"string"},"maxItems":2,"type":["array","string","null"]}},"type":"object"},` +
				`"secretName":{"type":["string","null"]},"tokenKey":{"type":["string","null"]},"tolerations":{"type":["object","array","null"]}}}`},
		{"one path, two shapes", "a: {A: {path: x, kind: int}, B: {path: x, kind: bool}}", "two shapes"},
		{"a value that holds another", "a: {A: {path: x, kind: int}, B: {path: x.y, kind: int}}", "is a value and holds"},
		{"a hook key", "a: {A: {path: env, kind: string}}", "hook keys"},
		{"an unknown key", "a: {A: {path: x, kind: string, default: y}}", "unknown field"},
	} {
		file := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(file, []byte(tc.settings), 0o600); err != nil {
			t.Fatal(err)
		}
		modules, err := readModuleProperties(file)
		got, _ := json.Marshal(modules)
		if err == nil && string(got) != tc.want || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %s, %v; want %s", tc.name, got, err, tc.want)
		}
	}
}

// TestConnectorSchemaNamesEveryField: a closed connector item rejects any runspec.Connector field it does not list.
func TestConnectorSchemaNamesEveryField(t *testing.T) {
	var fields []string
	for f := range reflect.TypeFor[runspec.Connector]().Fields() {
		fields = append(fields, strings.Split(f.Tag.Get("json"), ",")[0])
	}
	var props []string
	for k := range hookSchemas()["connectors"]["items"].(schema)["properties"].(schema) {
		props = append(props, k)
	}
	slices.Sort(fields)
	slices.Sort(props)
	if !slices.Equal(fields, props) {
		t.Errorf("connector schema properties = %v, runspec.Connector json fields = %v", props, fields)
	}
}

// TestHookCheckerMatchesTheSchemas: core's chart checks a rendered hooksTemplate with the walker and schema
// -helm prints, and the walker refuses a schema keyword it does not enforce.
func TestHookCheckerMatchesTheSchemas(t *testing.T) {
	want, err := helmChecker()
	if err != nil {
		t.Fatal(err)
	}
	have, err := os.ReadFile("../../helm/poseidon/templates/_hookschema.tpl")
	if err != nil || string(have) != want {
		t.Error("helm/poseidon/templates/_hookschema.tpl is stale: go run ./hack/gen-module-schema -helm > it")
	}
	for _, tc := range []struct {
		name string
		s    schema
		ok   bool
	}{
		{"the rendered hook schema", renderedHooksSchema(), true},
		{"a keyword the walker skips", schema{kType: tObj, kProps: schema{"x": schema{"enum": []string{"a"}}}}, false},
		{"an additionalProperties schema", schema{kType: tObj, "additionalProperties": schema{}}, false},
	} {
		if err := checkKeywords(tc.s, "hooks"); (err == nil) != tc.ok {
			t.Errorf("%s: checkKeywords = %v, want ok %t", tc.name, err, tc.ok)
		}
	}
}
