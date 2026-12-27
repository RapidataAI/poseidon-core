package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	networkingv1 "k8s.io/api/networking/v1"

	"github.com/RapidataAI/poseidon-core/gateway/internal/modhost"
	"github.com/RapidataAI/poseidon-core/gateway/modules/all"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// The chart's module switches render one list, under which the gateway runs exactly the
// modules set to enabled: true.
func TestTheChartRendersTheModulesTheGatewayRuns(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	ids := compiledIDs()
	switches := func(on bool) map[string]any {
		out := map[string]any{}
		for _, id := range ids {
			out[id] = map[string]any{"enabled": on}
		}
		return out
	}
	without := func(drop ...string) []string {
		return slices.DeleteFunc(slices.Clone(ids), func(s string) bool { return slices.Contains(drop, s) })
	}
	// Three default-off modules exercised with all three falsy shapes in one render.
	falsy := switches(true)
	falsy["memory"] = map[string]any{"enabled": false}
	falsy["splits"] = map[string]any{"enabled": nil}
	falsy["threads"] = nil

	setting := func(name string) []any { return []any{map[string]any{"name": name, "value": "1"}} }
	withEnv := switches(false)
	secret := func(name string) []any { return []any{map[string]any{"secretRef": map[string]any{"name": name}}} }
	withEnv["dump"] = map[string]any{"enabled": true, "env": setting("DUMP_ON"), "envFrom": secret("dump-on")}
	withEnv["splits"] = map[string]any{"enabled": false, "env": setting("SPLITS_OFF"), "envFrom": secret("splits-off")}

	for _, tc := range []struct {
		name    string
		modules map[string]any
		gateway map[string]any
		want    []string
		env     []string // literal env the gateway gets beyond the chart's own
	}{
		{"the chart's defaults", nil, nil, nil, nil},
		{"every module enabled: true", switches(true), nil, ids, nil},
		{"falsy module switches (false, nil enabled, null key)", falsy, nil, without("memory", "splits", "threads"), nil},
		{"every module enabled: false", switches(false), nil, nil, nil},
		{"preset core", map[string]any{"preset": "core"}, nil, []string{"dump", "transcripts"}, nil},
		{"preset core with threads enabled: true", map[string]any{"preset": "core", "threads": map[string]any{"enabled": true}},
			nil, []string{"dump", "threads", "transcripts"}, nil},
		{"preset core with dump enabled: false", map[string]any{"preset": "core", "dump": map[string]any{"enabled": false}},
			nil, []string{"transcripts"}, nil},
		{"a running module's env and gateway.extraEnv", withEnv, map[string]any{"extraEnv": setting("EXTRA")},
			[]string{"dump"}, []string{"DUMP_ON", "EXTRA"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			values := map[string]any{}
			if tc.modules != nil {
				values["modules"] = tc.modules
			}
			if tc.gateway != nil {
				values["gateway"] = tc.gateway
			}
			gateway := renderGatewayPod(t, helm, chart, valuesFile(t, values)).Containers[0]
			env := map[string]string{}
			for _, e := range gateway.Env {
				if e.Value != nil {
					env[e.Name] = *e.Value
				}
			}
			for _, name := range []string{"DUMP_ON", "SPLITS_OFF", "EXTRA"} {
				if _, got := env[name]; got != slices.Contains(tc.env, name) {
					t.Errorf("the gateway gets %s: %t, want %t", name, got, !got)
				}
			}
			var secrets []string
			for _, f := range gateway.EnvFrom {
				if f.SecretRef.Name != "" {
					secrets = append(secrets, f.SecretRef.Name)
				}
				if f.ConfigMapRef.Name != "" {
					t.Errorf("the gateway loads ConfigMap %s, which no value names", f.ConfigMapRef.Name)
				}
			}
			var wantSecrets []string
			if slices.Contains(tc.env, "DUMP_ON") {
				wantSecrets = []string{"dump-on"}
			}
			if !slices.Equal(secrets, wantSecrets) {
				t.Errorf("the gateway reads env from secrets %v, want %v", secrets, wantSecrets)
			}
			if _, ok := env[modhost.EnvEnabled]; !ok {
				t.Fatalf("the chart renders no %s", modhost.EnvEnabled)
			}
			for k := range env {
				if strings.HasPrefix(k, "POSEIDON_MODULES_") && k != modhost.EnvEnabled {
					t.Errorf("the chart renders %s; the gateway reads only %s", k, modhost.EnvEnabled)
				}
			}
			if got := runningModules(t, func(k string) string { return env[k] }); !slices.Equal(got, tc.want) {
				t.Errorf("the gateway runs %v, want %v (env %v)", got, tc.want, env)
			}
			// The operator learns each module that ships a vessel image, and its exposures, as its manifest says.
			type exposure struct {
				Name string `json:"name"`
				Port int32  `json:"port"`
				SSO  bool   `json:"sso"`
			}
			type vesselModule struct {
				ID        string     `json:"id"`
				Enabled   bool       `json:"enabled"`
				Exposures []exposure `json:"exposures"`
			}
			want := []vesselModule{}
			for _, m := range all.Compiled() {
				if man := m.Manifest(); man.Vessel != nil {
					vm := vesselModule{ID: man.ID, Enabled: slices.Contains(tc.want, man.ID), Exposures: []exposure{}}
					for _, e := range man.Vessel.Exposures {
						vm.Exposures = append(vm.Exposures, exposure{e.Name, e.Port, !e.Public})
					}
					want = append(want, vm)
				}
			}
			slices.SortFunc(want, func(a, b vesselModule) int { return strings.Compare(a.ID, b.ID) })
			operator := renderDeploymentPod(t, helm, chart, valuesFile(t, values), "templates/operator/deployment.yaml").Containers[0]
			got := []vesselModule{}
			for _, e := range operator.Env {
				if e.Name == "POSEIDON_VESSEL_MODULES" && e.Value != nil {
					if err := json.Unmarshal([]byte(*e.Value), &got); err != nil {
						t.Fatal(err)
					}
				}
			}
			if gotJSON, wantJSON := fmt.Sprint(got), fmt.Sprint(want); gotJSON != wantJSON {
				t.Errorf("the operator learns modules %s, want %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestTheChartNotesWarnWhenNoAgentModuleIsEnabled(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	// Copy NOTES.txt under a manifest filename so `helm template` renders it offline in both Helm 3 and 4.
	chart := filepath.Join(t.TempDir(), "poseidon")
	if err := os.CopyFS(chart, os.DirFS(chartWithoutDependencies(t))); err != nil {
		t.Fatal(err)
	}
	notesRaw, err := os.ReadFile(filepath.Join(chart, "templates", "NOTES.txt"))
	if err != nil {
		t.Fatal(err)
	}
	notesCheck := "{{- define \"test.notes\" -}}\n" + string(notesRaw) + "\n{{- end -}}\nnotes: |\n{{ include \"test.notes\" . | indent 2 }}\n"
	if err := os.WriteFile(filepath.Join(chart, "templates", "notes-check.yaml"), []byte(notesCheck), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		values   map[string]any
		wantWarn bool
	}{
		{"chart defaults", map[string]any{}, true},
		{"preset core only", map[string]any{"modules": map[string]any{"preset": "core"}}, true},
		{"external harness module enabled", map[string]any{"modules": map[string]any{"acme": map[string]any{"enabled": true}}}, false},
		{"defaultHarness set", map[string]any{"gateway": map[string]any{"defaultHarness": "acme-cli"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := valuesFile(t, tc.values)
			cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file,
				"--show-only", "templates/notes-check.yaml"}, requiredChartValues...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helm template notes-check.yaml: %v\n%s", err, out)
			}
			gotWarn := strings.Contains(string(out), "WARNING: No agent harness module is enabled")
			if gotWarn != tc.wantWarn {
				t.Errorf("NOTES.txt warning = %v, want %v\noutput:\n%s", gotWarn, tc.wantWarn, out)
			}
		})
	}
}

// TestTheChartRendersExtraInitContainers verifies the generic gateway extraInitContainers hook (useGatewayImage, tpl,
// enforced restricted securityContext).
func TestTheChartRendersExtraInitContainers(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	vals := map[string]any{
		"gateway": map[string]any{
			"extraInitContainers": []map[string]any{{
				"name":            "custom-init",
				"useGatewayImage": true,
				"command":         []string{"/custom-init"},
				"env": []map[string]any{{
					"name":  "PUBLIC_URL",
					"value": "{{ .Values.gateway.publicURL }}",
				}},
			}},
		},
		"vessel": map[string]any{
			"extraEnv": []map[string]any{{"name": "EXAMPLE_ENVS", "value": "prod"}},
			"connectors": []map[string]any{{
				"name": "db", "binary": "/usr/local/bin/db-conn",
			}},
		},
	}
	pod := renderGatewayPod(t, helm, chart, valuesFile(t, vals))
	gateway := pod.Containers[0]
	if len(pod.InitContainers) != 1 {
		t.Fatalf("init containers %+v, want one", pod.InitContainers)
	}
	initC := pod.InitContainers[0]
	if initC.Name != "custom-init" || initC.Image != gateway.Image || !slices.Equal(initC.Command, []string{"/custom-init"}) {
		t.Errorf("init container = %+v, want custom-init on %s", initC, gateway.Image)
	}
	var gotPublicURL string
	for _, e := range initC.Env {
		if e.Name == "PUBLIC_URL" && e.Value != nil {
			gotPublicURL = *e.Value
		}
	}
	if gotPublicURL == "" || strings.Contains(gotPublicURL, "{{") {
		t.Errorf("init container PUBLIC_URL = %q, want tpl-rendered value", gotPublicURL)
	}
	var hasConnEnv bool
	for _, e := range gateway.Env {
		if e.Name == "POSEIDON_RUNNER_CONNECTORS" && e.Value != nil && strings.Contains(*e.Value, "/usr/local/bin/db-conn") {
			hasConnEnv = true
		}
	}
	if !hasConnEnv {
		t.Errorf("gateway env missing POSEIDON_RUNNER_CONNECTORS: %+v", gateway.Env)
	}
}

func TestModulePreflight(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	podEnv := map[string]string{
		"POSEIDON_RUNNER_MODE":            runspec.RunnerModePod,
		"POSEIDON_RUN_POD_CONFIG_VERSION": podlayout.RunPodConfigVersion,
		"VESSEL_IMAGE":                    "example/org:1",
		"POSEIDON_PLATFORM_IMAGE":         "example/platform:1",
		"POSEIDON_RUN_GATEWAY_URL":        "http://poseidon-gateway:8080",
	}
	envWith := func(extra map[string]string) podlayout.EnvFunc {
		m := maps.Clone(podEnv)
		maps.Copy(m, extra)
		return func(k string) string { return m[k] }
	}
	for _, tc := range []struct {
		name    string
		modules []string
		extra   map[string]string
		wantErr bool
	}{
		{"sidecar mode skips check", []string{"write-runs"}, map[string]string{"POSEIDON_RUNNER_MODE": "sidecar", "POSEIDON_RUN_POD_CONFIG_VERSION": ""}, false},
		{"write-runs disabled skips check", []string{"dump"}, map[string]string{"POSEIDON_RUN_POD_CONFIG_VERSION": ""}, false},
		{"valid pod mode passes", []string{"write-runs"}, nil, false},
		{"invalid pod mode config fails boot", []string{"write-runs"}, map[string]string{"POSEIDON_RUN_POD_CONFIG_VERSION": ""}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := preflightModules(all.Core(), tc.modules, envWith(tc.extra), discard)
			if (err != nil) != tc.wantErr {
				t.Fatalf("preflightModules = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestTheChartRendersRunPodConfig(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	for _, tc := range []struct {
		name    string
		values  map[string]any
		want    map[string]string
		absent  []string
		wantErr bool
	}{
		{
			name:   "a numeric image tag renders as itself",
			values: map[string]any{"global": map[string]any{"imageTag": 456}},
			want:   map[string]string{"POSEIDON_MODULE_IMAGE": "poseidon-module-{id}:456", "POSEIDON_PLATFORM_IMAGE": "poseidon-platform:456"},
		},
		{
			name:   "a decimal image tag keeps its decimals",
			values: map[string]any{"global": map[string]any{"imageTag": 1.25}},
			want:   map[string]string{"POSEIDON_MODULE_IMAGE": "poseidon-module-{id}:1.25"},
		},
		{
			name:   "a zero image tag is set",
			values: map[string]any{"global": map[string]any{"imageTag": "v9"}, "images": map[string]any{"platform": map[string]any{"tag": 0}}},
			want:   map[string]string{"POSEIDON_PLATFORM_IMAGE": "poseidon-platform:0"},
		},
		{
			// Empty is gvisor in the operator too (ParseDindMode).
			name: "empty dind mode is gvisor + pull secret + neutral defaults",
			values: map[string]any{
				"imagePullSecret": map[string]any{"enabled": true, "username": "example"},
				"vessel": map[string]any{
					"dind":   map[string]any{"mode": ""},
					"runner": map[string]any{"mode": "pod"},
				},
			},
			want: map[string]string{
				"POSEIDON_RUN_POD_CONFIG_VERSION":          "2",
				"POSEIDON_RUN_POD_RUNTIME_CLASS":           "gvisor",
				"POSEIDON_RUN_POD_SANDBOX_RUNTIME_CLASSES": "gvisor",
				"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS":      "ghcr-pull-secret",
			},
			absent: []string{
				"POSEIDON_RUN_POD_LABELS",
				"POSEIDON_RUN_POD_RUN_LABEL",
			},
		},
		{
			name: "gvisor + global.podLabels + explicit runLabelKey",
			values: map[string]any{
				"global":          map[string]any{"podLabels": map[string]any{"example.com/log-export": "filelog"}},
				"imagePullSecret": map[string]any{"enabled": true, "username": "example"},
				"vessel": map[string]any{
					"dind": map[string]any{"mode": "gvisor"},
					"runner": map[string]any{
						"mode": "pod",
						"pod":  map[string]any{"runLabelKey": "poseidon.codes/run"},
					},
				},
			},
			want: map[string]string{
				"POSEIDON_RUN_POD_CONFIG_VERSION":          "2",
				"POSEIDON_RUN_POD_RUNTIME_CLASS":           "gvisor",
				"POSEIDON_RUN_POD_SANDBOX_RUNTIME_CLASSES": "gvisor",
				"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS":      "ghcr-pull-secret",
				"POSEIDON_RUN_POD_LABELS":                  `{"example.com/log-export":"filelog"}`,
				"POSEIDON_RUN_POD_RUN_LABEL":               "poseidon.codes/run",
			},
		},
		{
			name: "generic cluster opts out of labels, pull secrets, and run label",
			values: map[string]any{
				"vessel": map[string]any{
					"dind": map[string]any{"mode": "privileged"},
					"runner": map[string]any{
						"mode": "pod",
						"pod": map[string]any{
							"labels":           map[string]any{},
							"runLabelKey":      "",
							"imagePullSecrets": []any{},
						},
					},
				},
			},
			want: map[string]string{
				"POSEIDON_RUN_POD_CONFIG_VERSION": "2",
			},
			absent: []string{
				"POSEIDON_RUN_POD_RUNTIME_CLASS",
				"POSEIDON_RUN_POD_SANDBOX_RUNTIME_CLASSES",
				"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS",
				"POSEIDON_RUN_POD_LABELS",
				"POSEIDON_RUN_POD_RUN_LABEL",
			},
		},
		{
			name: "privileged dind with explicit gvisor runtimeClassName preserves pull secret fallback",
			values: map[string]any{
				"imagePullSecret": map[string]any{"enabled": true, "username": "example"},
				"vessel": map[string]any{
					"dind": map[string]any{"mode": "privileged"},
					"runner": map[string]any{
						"mode": "pod",
						"pod":  map[string]any{"runtimeClassName": "gvisor"},
					},
				},
			},
			want: map[string]string{
				"POSEIDON_RUN_POD_CONFIG_VERSION":          "2",
				"POSEIDON_RUN_POD_RUNTIME_CLASS":           "gvisor",
				"POSEIDON_RUN_POD_SANDBOX_RUNTIME_CLASSES": "gvisor",
				"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS":      "ghcr-pull-secret",
			},
		},
		{
			name: "a pull secret you create yourself is wired without a username",
			values: map[string]any{
				"imagePullSecret": map[string]any{"enabled": true, "createSecret": false, "secretName": "own-pull"},
				"vessel":          map[string]any{"runner": map[string]any{"mode": "pod"}},
			},
			want: map[string]string{"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS": "own-pull"},
		},
		{
			name: "pull secret disabled renders no run pod pull secret",
			values: map[string]any{
				"vessel": map[string]any{"runner": map[string]any{"mode": "pod"}},
			},
			want:   map[string]string{"POSEIDON_RUN_POD_CONFIG_VERSION": "2"},
			absent: []string{"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS"},
		},
		{
			name: "gvisor dind with explicit runc override does not strip runc",
			values: map[string]any{
				"vessel": map[string]any{
					"dind": map[string]any{"mode": "gvisor"},
					"runner": map[string]any{
						"mode": "pod",
						"pod":  map[string]any{"runtimeClassName": "runc"},
					},
				},
			},
			want: map[string]string{
				"POSEIDON_RUN_POD_CONFIG_VERSION": "2",
				"POSEIDON_RUN_POD_RUNTIME_CLASS":  "runc",
			},
			absent: []string{"POSEIDON_RUN_POD_SANDBOX_RUNTIME_CLASSES"},
		},
		{
			name: "explicit empty slices override pull secret and gvisor fallbacks",
			values: map[string]any{
				"imagePullSecret": map[string]any{"enabled": true, "username": "example"},
				"vessel": map[string]any{
					"dind": map[string]any{"mode": "gvisor"},
					"runner": map[string]any{
						"mode": "pod",
						"pod": map[string]any{
							"sandboxRuntimeClasses": []any{},
							"imagePullSecrets":      []any{},
							"labels":                map[string]any{"team": "platform"},
							"runLabelKey":           "acme.io/run",
						},
					},
				},
			},
			want: map[string]string{
				"POSEIDON_RUN_POD_CONFIG_VERSION": "2",
				"POSEIDON_RUN_POD_LABELS":         `{"team":"platform"}`,
				"POSEIDON_RUN_POD_RUN_LABEL":      "acme.io/run",
			},
			absent: []string{
				"POSEIDON_RUN_POD_SANDBOX_RUNTIME_CLASSES",
				"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS",
			},
		},
		{
			name: "custom sessions pull secrets",
			values: map[string]any{
				"vessel": map[string]any{
					"runner": map[string]any{
						"mode": "pod",
						"pod":  map[string]any{"imagePullSecrets": []string{"sessions-regcred"}},
					},
				},
			},
			want: map[string]string{
				"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS": "sessions-regcred",
			},
		},
		{
			name: "non-string label value fails template",
			values: map[string]any{
				"vessel": map[string]any{
					"runner": map[string]any{
						"mode": "pod",
						"pod":  map[string]any{"labels": map[string]any{"n": 1000000}},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "string imagePullSecrets fails template",
			values: map[string]any{
				"vessel": map[string]any{
					"runner": map[string]any{
						"mode": "pod",
						"pod":  map[string]any{"imagePullSecrets": "regcred"},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "object-shaped imagePullSecrets fails template",
			values: map[string]any{
				"vessel": map[string]any{
					"runner": map[string]any{
						"mode": "pod",
						"pod":  map[string]any{"imagePullSecrets": []any{map[string]any{"name": "regcred"}}},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "string sandboxRuntimeClasses fails template",
			values: map[string]any{
				"vessel": map[string]any{
					"runner": map[string]any{
						"mode": "pod",
						"pod":  map[string]any{"sandboxRuntimeClasses": "gvisor"},
					},
				},
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := valuesFile(t, tc.values)
			if tc.wantErr {
				cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file,
					"--show-only", "templates/gateway/deployment.yaml"}, requiredChartValues...)...)
				if out, err := cmd.CombinedOutput(); err == nil {
					t.Fatalf("expected helm template error, got:\n%s", out)
				}
				return
			}
			env := renderGatewayEnvFile(t, helm, chart, file)
			for k, want := range tc.want {
				if got := env[k]; got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
			for _, k := range tc.absent {
				if got, ok := env[k]; ok {
					t.Errorf("%s = %q, want absent", k, got)
				}
			}
			pull, _ := tc.values["imagePullSecret"].(map[string]any)
			wantPull := ""
			if pull["enabled"] == true {
				wantPull = "ghcr-pull-secret"
				if n, ok := pull["secretName"].(string); ok {
					wantPull = n
				}
			}
			gotPull := ""
			for _, e := range renderDeploymentPod(t, helm, chart, file, "templates/operator/deployment.yaml").Containers[0].Env {
				if e.Name == "POSEIDON_VESSEL_PULL_SECRET" && e.Value != nil {
					gotPull = *e.Value
				}
			}
			if gotPull != wantPull {
				t.Errorf("operator POSEIDON_VESSEL_PULL_SECRET = %q, want %q", gotPull, wantPull)
			}
		})
	}
}

// deployValuesEnv lists deployments' values files (path-list separated) to check before a module
// change merges: a compiled-in id one of them does not name stays off there.
const deployValuesEnv = "POSEIDON_DEPLOY_VALUES"

func TestEveryDeploymentNamesEveryModule(t *testing.T) {
	t.Parallel()
	files := filepath.SplitList(os.Getenv(deployValuesEnv))
	if len(files) == 0 {
		t.Skip(deployValuesEnv + " names no deployment's values file")
	}
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Fatal("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	ids := compiledIDs()
	for _, file := range files {
		t.Run(filepath.Base(filepath.Dir(file)), func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var values struct {
				Modules map[string]any `yaml:"modules"`
			}
			if err := yaml.Unmarshal(raw, &values); err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				if _, ok := values.Modules[id]; !ok {
					t.Errorf("%s has no modules.%s, so the gateway there does not run it", file, id)
				}
			}
			env := renderGatewayEnvFile(t, helm, chart, file)
			running := runningModules(t, func(k string) string { return env[k] })
			t.Logf("the gateway runs %d of %d compiled-in modules: %v", len(running), len(ids), running)
		})
	}
}

func compiledIDs() []string {
	var ids []string
	for _, m := range all.Compiled() {
		ids = append(ids, m.Manifest().ID)
	}
	slices.Sort(ids)
	return ids
}

func runningModules(t *testing.T, getenv func(string) string) []string {
	t.Helper()
	host, err := modhost.New(modhost.Config{Modules: all.Compiled(), Getenv: getenv,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ids := host.EnabledIDs()
	slices.Sort(ids)
	if len(ids) == 0 {
		return nil
	}
	return ids
}

// chartWithoutDependencies returns the path to helm/poseidon.
func chartWithoutDependencies(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "helm", "poseidon"))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func valuesFile(t *testing.T, values map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "values.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func renderGatewayEnvFile(t *testing.T, helm, chart, file string) map[string]string {
	t.Helper()
	env := map[string]string{}
	for _, c := range renderGatewayPod(t, helm, chart, file).Containers {
		for _, e := range c.Env {
			if e.Value != nil {
				env[e.Name] = *e.Value
			}
		}
	}
	return env
}

type podEnv struct {
	Name      string  `yaml:"name"`
	Value     *string `yaml:"value"`
	ValueFrom struct {
		SecretKeyRef struct {
			Name     string `yaml:"name"`
			Key      string `yaml:"key"`
			Optional bool   `yaml:"optional"`
		} `yaml:"secretKeyRef"`
	} `yaml:"valueFrom"`
}

type podContainer struct {
	Name    string       `yaml:"name"`
	Image   string       `yaml:"image"`
	Command []string     `yaml:"command"`
	Env     []podEnv     `yaml:"env"`
	EnvFrom []podEnvFrom `yaml:"envFrom"`
}

type podEnvFrom struct {
	SecretRef struct {
		Name string `yaml:"name"`
	} `yaml:"secretRef"`
	ConfigMapRef struct {
		Name string `yaml:"name"`
	} `yaml:"configMapRef"`
}

type gatewayPod struct {
	Containers     []podContainer `yaml:"containers"`
	InitContainers []podContainer `yaml:"initContainers"`
	Volumes        []struct {
		Name   string `yaml:"name"`
		Secret struct {
			SecretName string `yaml:"secretName"`
		} `yaml:"secret"`
	} `yaml:"volumes"`
}

// renderGatewayPod renders the gateway Deployment with a values file and returns its Pod spec.
func renderGatewayPod(t *testing.T, helm, chart, file string) gatewayPod {
	t.Helper()
	return renderDeploymentPod(t, helm, chart, file, "templates/gateway/deployment.yaml")
}

func renderDeploymentPod(t *testing.T, helm, chart, file, tmpl string) gatewayPod {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file,
		"--show-only", tmpl}, chartValuesFor(t, file)...)...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	var deployment struct {
		Spec struct {
			Template struct {
				Spec gatewayPod `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(out, &deployment); err != nil {
		t.Fatal(err)
	}
	return deployment.Spec.Template.Spec
}

func TestTheChartRendersNeutralVCSConfigToGatewayAndOperator(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	file := valuesFile(t, map[string]any{
		"vcs": map[string]any{
			"host":              "gitlab.example.com",
			"defaultNamespace":  "acme/platform",
			"allowedNamespaces": []string{"acme/platform", "acme/shared"},
		},
	})
	want := map[string]string{
		"POSEIDON_VCS_HOST":               "gitlab.example.com",
		"POSEIDON_VCS_DEFAULT_NAMESPACE":  "acme/platform",
		"POSEIDON_VCS_ALLOWED_NAMESPACES": "acme/platform,acme/shared",
	}
	for _, tmpl := range []string{"templates/gateway/deployment.yaml", "templates/operator/deployment.yaml"} {
		pod := renderDeploymentPod(t, helm, chart, file, tmpl)
		env := map[string]string{}
		for _, e := range pod.Containers[0].Env {
			if e.Value != nil {
				env[e.Name] = *e.Value
			}
		}
		for k, wantVal := range want {
			if env[k] != wantVal {
				t.Errorf("%s: %s = %q, want %q", tmpl, k, env[k], wantVal)
			}
		}
	}
	lint := exec.Command(helm, append([]string{"lint", chart, "-f", file}, requiredChartValues...)...)
	if out, err := lint.CombinedOutput(); err != nil {
		t.Errorf("helm lint: %v\n%s", err, out)
	}
}

// TestTheSchemaRejectsKeysNoChartReads: a key no chart reads fails the render, at every level core owns,
// while modules.<id> stays open to the keys of the chart that ships the module.
func TestTheSchemaRejectsKeysNoChartReads(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	m := func(kv ...any) map[string]any {
		out := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		values map[string]any
		want   string // "" renders
	}{
		{"a top-level key", m("runCredentials", m("capabilities", []any{})), "additional properties 'runCredentials' not allowed"},
		{"a root secretStore", m("secretStore", m("create", true)), "additional properties 'secretStore' not allowed"},
		{"a gateway key", m("gateway", m("snapshots", m("bucket", "b"))), "additional properties 'snapshots' not allowed"},
		{"a gateway.packs switch", m("gateway", m("packs", m("resolve", true))), "additional properties 'resolve' not allowed"},
		{"a vessel key", m("vessel", m("clusterIssuer", "ca")), "additional properties 'clusterIssuer' not allowed"},
		{"a db block", m("db", m("enabled", true)), "additional properties 'db' not allowed"},
		{"a key of a core module", m("modules", m("dump", m("enabled", true, "bukket", "b"))), "additional properties 'bukket' not allowed"},
		{"a hook of the wrong type", m("modules", m("acme", m("env", "X=1"))), "/modules/acme/env"},
		{"a module no image compiles in", m("modules", m("weathr", m("enabled", true))), "modules.weathr: no module of this deployment has that id"},
		{"a module id outside the grammar", m("modules", m("Acme_x", m("enabled", true))), "Acme_x"},
		{"an exposure on a port the session pod serves", m("modules", m("acme", m("vesselExposures", []any{m("name", "web", "port", 3000)}))), "/modules/acme/vesselExposures/0"},
		{"an exposure under a vessel-host prefix", m("modules", m("acme", m("vesselExposures", []any{m("name", "ves-x", "port", 4000)}))), "/modules/acme/vesselExposures/0"},
		{"recording on another port", m("modules", m("acme", m("vesselExposures", []any{m("name", "recording", "port", 4000)}))), "/modules/acme/vesselExposures/0"},
		{"an exposure the browser module ships", m("modules", m("acme", m("vesselExposures", []any{m("name", "recording", "port", 8930, "sso", false)}))), ""},
		{"a hook item of the wrong shape", m("modules", m("acme", m("vessel", m("extra", true)))), "additional properties 'extra' not allowed"},
		{"a sibling chart's own key", m("modules", m("acme", m("enabled", true, "ownDomains", []any{"example.com"}))), ""},
		{"a core-only self-host's values", m(
			"images", m("gateway", m("repository", "ghcr.io/acme/gw", "tag", "v1"), "operator", m("repository", "ghcr.io/acme/op", "tag", "v1"),
				"platform", m("repository", "ghcr.io/acme/pf", "tag", "v1"), "vessel", m("repository", "ghcr.io/acme/os", "tag", "v1")),
			"ingress", m("envoy", m("resources", m("requests", m("cpu", "100m")), "service", m("loadBalancerIP", "10.0.0.1"))),
			"gateway", m("resources", m("limits", m("memory", "1Gi"))),
			"operator", m("resources", m("limits", m("memory", "1Gi"))),
			"storage", m("s3", m("credentialsSecret", m("name", "s3"))),
			"vessel", m("agentCpuRequest", "500m", "agentMemoryRequest", "2Gi"),
			"modules", m("sketches", m("enabled", true, "vesselImage", true)),
		), ""},
		{"the settings a hub overlay sets", m(
			"gateway", m("annotations", m("reloader.stakater.com/auto", "true")),
			"operator", m("annotations", m("reloader.stakater.com/auto", "true")),
			"vesselRBAC", m("kubectlReadOnly", true, "extraReadRules", []any{m("apiGroups", []any{"argoproj.io"}, "resources", []any{"applications"})}),
			"sessions", m("networkPolicy", m("blockMetadataServer", false)),
			"orgEnv", m("secretName", "org-env", "caCertKeys", []any{"POSEIDON_CA_CERT_PROD"}),
			"vessel", m("machineProfiles", m("highmem", m("enabled", false, "label", "High memory", "switchable", true,
				"storageClass", "standard-rwo", "resources", m("requests", m("cpu", "8"))))),
		), ""},
		{"a read rule that reaches a pod's shell", m("vesselRBAC", m("extraReadRules", []any{m("apiGroups", []any{""}, "resources", []any{"pods/exec"})})), "/vesselRBAC/extraReadRules/0/resources/0"},
		{"a read rule with a field no template reads", m("vesselRBAC", m("extraReadRules", []any{m("apiGroups", []any{""}, "resources", []any{"nodes"}, "verbs", []any{"delete"})})), "additional properties 'verbs' not allowed"},
		{"an init container rendered twice", m(
			"modules", m("acme", m("enabled", true, "init", m("command", []any{"/acme-init"}))),
			"gateway", m("extraInitContainers", []any{m("name", "acme-init", "image", "busybox")}),
		), "init container acme-init is rendered twice"},
		{"Kubernetes passthrough", m("gateway", m("resources", m("requests", m("cpu", "1"), "anything", m()))), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := valuesFile(t, tc.values)
			var stderr bytes.Buffer
			cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file}, requiredChartValues...)...)
			cmd.Stderr = &stderr
			err := cmd.Run()
			if tc.want == "" && err != nil {
				t.Fatalf("render = %v %s, want it to render", err, stderr.String())
			}
			if tc.want != "" && (err == nil || !strings.Contains(stderr.String(), tc.want)) {
				t.Fatalf("render = %v %s, want failure containing %q", err, stderr.String(), tc.want)
			}
		})
	}
}

const endpointJSON = `[{"apiKeyEnv":"OPENCODE_PROVIDER_KEY_MY_LLM","baseURL":"http://vllm:8000/v1","id":"my-llm",` +
	`"models":[{"id":"qwen3-coder"}]}]`

func TestConsolidatedChartConfig(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	cases := []struct {
		name     string
		values   map[string]any
		want     map[string]string
		operator map[string]string
	}{
		{
			name: "canonical module authz vcs and oidc keys",
			values: map[string]any{
				"vcs": map[string]any{
					"gitAuthor": map[string]any{"name": "Bot", "email": "bot@example.com"},
				},
				"modules": map[string]any{
					"mcp": map[string]any{
						"enabled":                true,
						"oauthPublicRedirectURL": "https://ext.example.com/auth/mcp/callback",
						"oauthClients": []any{map[string]any{
							"tokenOrigin": "https://oauth2.googleapis.com", "clientID": "cid", "clientSecretName": "mcp-sec",
						}},
					},
					"write-runs": map[string]any{
						"enabled": true,
						"credentials": map[string]any{
							"mountPath": "/etc/custom-runs",
							"capabilities": []any{map[string]any{
								"slug": "mongo-write", "secretName": "run-mongo",
							}},
						},
					},
				},
				"ingress": map[string]any{
					"external": map[string]any{"enabled": true, "host": "ext.example.com"},
				},
				"gateway": map[string]any{
					"authz": map[string]any{
						"admins": []string{"admin@example.com"},
					},
					"oidc": map[string]any{
						"enabled":               true,
						"trustUnverifiedEmail":  true,
						"issuerURL":             "https://idp.example.com",
						"redirectURL":           "https://poseidon.example.com/auth/callback",
						"postLogoutRedirectURL": "https://example.com/bye",
					},
				},
			},
			want: map[string]string{
				"POSEIDON_GIT_AUTHOR_NAME":               "Bot",
				"POSEIDON_GIT_AUTHOR_EMAIL":              "bot@example.com",
				"POSEIDON_MCP_OAUTH_PUBLIC_REDIRECT_URL": "https://ext.example.com/auth/mcp/callback",
				"POSEIDON_RUN_CREDENTIALS_DIR":           "/etc/custom-runs",
				"POSEIDON_ADMINS":                        "admin@example.com",
				"OIDC_TRUST_UNVERIFIED_EMAIL":            "true",
				"OIDC_POST_LOGOUT_REDIRECT_URL":          "https://example.com/bye",
			},
		},
		{
			name: "an OpenCode endpoint reaches the gateway, and every vessel with its key Secret",
			values: map[string]any{
				"vessel": map[string]any{"extraEnv": []any{map[string]any{"name": "FOO", "value": "bar"}}},
				"modules": map[string]any{"openrouter": map[string]any{"enabled": true, "providers": []any{map[string]any{
					"id": "my-llm", "baseURL": "http://vllm:8000/v1", "apiKeySecret": map[string]any{"name": "llm", "key": "api-key"},
					"models": []any{map[string]any{"id": "qwen3-coder"}},
				}}}},
			},
			want: map[string]string{"POSEIDON_OPENCODE_PROVIDERS": endpointJSON},
			operator: map[string]string{"POSEIDON_VESSEL_EXTRA_ENV": `[{"name":"FOO","value":"bar"},` +
				`{"name":"POSEIDON_OPENCODE_PROVIDERS","value":` + strconv.Quote(endpointJSON) + `},` +
				`{"name":"OPENCODE_PROVIDER_KEY_MY_LLM","valueFrom":{"secretKeyRef":{"key":"api-key","name":"llm"}}}]`},
		},
		{
			name:   "the org's sidebar rules reach the gateway as a mounted file",
			values: map[string]any{"gateway": map[string]any{"sidebar": map[string]any{"orgRules": "section team \"Team\"\n  when shared\n"}}},
			want:   map[string]string{"POSEIDON_SIDEBAR_ORG_RULES": "/etc/poseidon/sidebar/org.rules"},
		},
		{
			name:     "no endpoint while the module is off",
			values:   map[string]any{"modules": map[string]any{"openrouter": map[string]any{"providers": []any{map[string]any{"id": "x", "baseURL": "http://x", "models": []any{map[string]any{"id": "m"}}}}}}},
			want:     map[string]string{"POSEIDON_OPENCODE_PROVIDERS": "", "POSEIDON_SIDEBAR_ORG_RULES": ""},
			operator: map[string]string{"POSEIDON_VESSEL_EXTRA_ENV": ""},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := valuesFile(t, tc.values)
			env := renderGatewayEnvFile(t, helm, chart, file)
			for k, wantVal := range tc.want {
				if env[k] != wantVal {
					t.Errorf("%s = %q, want %q", k, env[k], wantVal)
				}
			}
			if tc.operator == nil {
				return
			}
			op := renderOperatorEnv(t, renderChart(t, helm, chart, file))
			for k, wantVal := range tc.operator {
				if op[k] != wantVal {
					t.Errorf("operator %s = %q, want %q", k, op[k], wantVal)
				}
			}
		})
	}
}

func TestDeploymentHooksFollowModuleSwitch(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm unavailable")
	}
	chart := chartWithoutDependencies(t)
	const base = `ingress:
  external: {enabled: true, host: hooks.example}
gateway:
  extraVolumes: [{name: base-data, emptyDir: {}}]
  extraVolumeMounts: [{name: base-data, mountPath: /base-data}]
vessel:
  extraEnv: [{name: BASE_VESSEL, value: active}]
  connectors: [{name: base-connector, binary: /bin/base}]
`
	file := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(file, []byte(base), 0600); err != nil {
		t.Fatal(err)
	}
	baseline := renderChart(t, helm, chart, file)
	const hooks = `externalPaths: [/input/feed]
externalExactPaths: [/auth/input/callback]
sessionExtraEgress: [{to: [{podSelector: {matchLabels: {app: sample-peer}}}]}]
envFrom: [{configMapRef: {name: sample-gateway-config}}]
env: [{name: SAMPLE_TOKEN, valueFrom: {secretKeyRef: {name: sample-credentials, key: token}}}]
operator:
  envFrom: [{configMapRef: {name: sample-operator-config}}]
  env: [{name: SAMPLE_OPERATOR, value: active}]
vessel:
  env: [{name: SAMPLE_VESSEL, value: active}]
connectors: [{name: sample-connector, binary: /bin/sample}]
volumes: [{name: sample-data, emptyDir: {}}]
volumeMounts: [{name: sample-data, mountPath: /sample-data}]
init:
  command: [/sample-init]
  env: [{name: SAMPLE_OWNER, valueFrom: {secretKeyRef: {name: sample-owner, key: password}}}]
`
	// The same hooks written by hand, and rendered from the module's own keys by a hooksTemplate.
	templated := strings.NewReplacer("/input/feed", "{{ .Module.feed }}", "sample-credentials", "{{ .Module.secretName }}").Replace(hooks)
	for _, shape := range []struct{ name, block string }{
		{"by hand", indent(hooks, "    ")},
		{"hooksTemplate", "    feed: /input/feed\n    secretName: sample-credentials\n    hooksTemplate: |\n" + indent(templated, "      ")},
	} {
		for _, on := range []bool{false, true} {
			values := fmt.Sprintf(base+"modules:\n  sample:\n    enabled: %t\n%s", on, shape.block)
			if err := os.WriteFile(file, []byte(values), 0600); err != nil {
				t.Fatal(err)
			}
			docs := renderChart(t, helm, chart, file)
			if !on && !reflect.DeepEqual(docs, baseline) {
				t.Error("disabled module changed the rendered chart")
			}
			checkModuleRoutes(t, docs, "hooks.example", on, map[string]networkingv1.PathType{
				"/input/feed":          networkingv1.PathTypePrefix,
				"/auth/input/callback": networkingv1.PathTypeExact,
			})
			targets := map[string]map[string]int{
				"gateway": {
					"sample-connector": 1, `"name":"sample-data"`: 2, "/sample-data": 1,
					// The ConfigMaps it loads also land once in the Reloader annotation.
					"sample-gateway-config": 3, "sample-credentials": 2, "SAMPLE_TOKEN": 2,
					`"name":"sample-init"`: 1, "/sample-init": 1, "sample-owner": 1,
				},
				"operator": {
					"sample-connector": 1, "SAMPLE_OPERATOR": 1, "SAMPLE_VESSEL": 1,
					"sample-operator-config": 2,
				},
			}
			for target, markers := range targets {
				out, err := json.Marshal(docs["Deployment/poseidon/poseidon-"+target])
				if err != nil {
					t.Fatal(err)
				}
				existing := []string{"base-connector", "BASE_VESSEL"}
				if target == "gateway" {
					existing = []string{"base-connector", "base-data", "/base-data"}
				}
				for _, marker := range existing {
					if !bytes.Contains(out, []byte(marker)) {
						t.Errorf("%s lost %s", target, marker)
					}
				}
				for marker, want := range markers {
					if !on {
						want = 0
					}
					if got := bytes.Count(out, []byte(marker)); got != want {
						t.Errorf("%s %s enabled=%t: found %s %d times, want %d", shape.name, target, on, marker, got, want)
					}
				}
			}
		}
	}
}

func indent(s, by string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return by + strings.Join(lines, "\n"+by) + "\n"
}

func TestExternalExactPathsInheritHost(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm unavailable")
	}
	const host = "hub.example.org"
	modules := map[string]any{}
	want := map[string]networkingv1.PathType{}
	for _, provider := range []string{"mail", "calendar"} {
		path := "/auth/notes/" + provider + "/callback"
		modules["notes-"+provider] = map[string]any{
			"enabled": true, "publicRedirectURL": "https://" + host + path, "externalExactPaths": []string{path},
		}
		want[path] = networkingv1.PathTypeExact
	}
	file := valuesFile(t, map[string]any{
		"ingress": map[string]any{"external": map[string]any{"enabled": true, "host": host}},
		"modules": modules,
	})
	checkModuleRoutes(t, renderChart(t, helm, chartWithoutDependencies(t), file), host, true, want)
}

func checkModuleRoutes(t *testing.T, docs map[string]map[string]any, host string, enabled bool, want map[string]networkingv1.PathType) {
	t.Helper()
	seen := map[string]int{}
	for _, doc := range docs {
		if doc["kind"] != "Ingress" {
			continue
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		var ingress networkingv1.Ingress
		if err := json.Unmarshal(raw, &ingress); err != nil {
			t.Fatal(err)
		}
		for _, rule := range ingress.Spec.Rules {
			if rule.HTTP == nil {
				continue
			}
			for _, route := range rule.HTTP.Paths {
				kind, ok := want[route.Path]
				if !ok {
					continue
				}
				seen[route.Path]++
				if rule.Host != host || route.PathType == nil || *route.PathType != kind || route.Backend.Service == nil || route.Backend.Service.Name != "poseidon-gateway" {
					t.Errorf("unexpected module route on %s: %+v", rule.Host, route)
				}
			}
		}
	}
	count := 0
	if enabled {
		count = 1
	}
	for path := range want {
		if seen[path] != count {
			t.Errorf("%s rendered %d times, want %d", path, seen[path], count)
		}
	}
}

func TestTheChartReadsAnOIDCCookieSecretYouCreated(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	file := valuesFile(t, map[string]any{
		"secrets": map[string]any{"mode": "external-secrets"},
		"gateway": map[string]any{"oidc": map[string]any{"enabled": true, "issuerURL": "https://idp.example",
			"redirectURL": "https://poseidon.test/auth/callback", "cookieSecretName": "own-cookie"}},
	})
	for _, e := range renderGatewayPod(t, helm, chart, file).Containers[0].Env {
		if e.Name == "OIDC_COOKIE_SECRET" && e.ValueFrom.SecretKeyRef.Name == "own-cookie" {
			return
		}
	}
	t.Fatal("OIDC_COOKIE_SECRET is not read from cookieSecretName without cookieSecretRemoteKey")
}

// settingsValues are the settings of a module named sample, as poseidon-build writes them.
const settingsValues = `modules:
  settings:
    sample:
      MAX: {path: quotas.max, kind: int}
      FLAG: {path: flag, kind: bool}
      NAMES: {path: names, kind: list}
      TEXT: {path: text, kind: string}
      TOLERATIONS: {path: tolerations, kind: json}
      USER: {kind: string, secretRef: {name: userSecret, key: user, optional: true}}
      TOKEN: {kind: string, secretRef: {name: secretName, keyPath: tokenKey}}`

// Core's chart renders a module's declared settings into the gateway's and its init container's env, and an entry the
// deployment also wrote by hand once.
func TestTheChartRendersModuleSettings(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm unavailable")
	}
	chart := chartWithoutDependencies(t)
	const init = `init: {command: [/x]}`
	for _, tc := range []struct{ name, module, want string }{
		{"nothing set", `quotas: {max: null}, names: [], text: "", tolerations: []`, ""},
		{"zero values", `quotas: {max: 0}, flag: false`, "FLAG=false MAX=0"},
		{"every kind", `quotas: {max: 5000000}, flag: true, names: [a b, c], text: hi, tolerations: [{key: k}], userSecret: u, secretName: s, tokenKey: t`,
			`FLAG=true MAX=5000000 NAMES=a b,c TEXT=hi TOKEN=s/t TOLERATIONS=[{"key":"k"}] USER=u/user?`},
		// Kubernetes reads $$ as $, so the module gets the text a ConfigMap would have given it.
		{"text Kubernetes would expand", `text: "$(HOME) $5 $$"`, "TEXT=$$(HOME) $$5 $$$$"},
		{"a comma-separated list", `names: "a,b"`, "NAMES=a,b"},
		{"by hand and by a hook too", `quotas: {max: 3}, userSecret: u, hooksTemplate: "env: [{name: MAX, value: \"3\"}]", env: [{name: MAX, value: "3"},
    {name: USER, valueFrom: {secretKeyRef: {name: u, key: user, optional: true}}}]`, "MAX=3 USER=u/user?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "values.yaml")
			if err := os.WriteFile(file, []byte(settingsValues+"\n  sample: {enabled: true, "+init+", "+tc.module+"}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			pod := renderGatewayPod(t, helm, chart, file)
			for at, env := range map[string][]podEnv{"gateway": pod.Containers[0].Env, "init": pod.InitContainers[0].Env} {
				var got []string
				for _, e := range env {
					if !slices.Contains([]string{"MAX", "FLAG", "NAMES", "TEXT", "TOLERATIONS", "USER", "TOKEN"}, e.Name) {
						continue
					}
					if e.Value != nil {
						got = append(got, e.Name+"="+*e.Value)
						continue
					}
					ref := e.ValueFrom.SecretKeyRef
					got = append(got, e.Name+"="+ref.Name+"/"+ref.Key+map[bool]string{true: "?"}[ref.Optional])
				}
				slices.Sort(got)
				if strings.Join(got, " ") != tc.want {
					t.Errorf("the %s container has %q, want %q", at, got, tc.want)
				}
			}
		})
	}
}

// Kubernetes resolves $(NAME) against earlier entries only: what core renders comes first, then the modules' hooks and
// hand-written env by module id, then gateway.extraEnv.
func TestTheChartOrdersModuleEnv(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm unavailable")
	}
	file := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(file, []byte(settingsValues+`
  acme: {enabled: true, hooksTemplate: "env: [{name: A, value: $(POSEIDON_DUMP_PREFIX)}]"}
  dump: {enabled: true, bucket: b, prefix: x}
  notes: {enabled: true, env: [{name: B, value: b}]}
  sample: {enabled: true, quotas: {max: 1}, hooksTemplate: "env: [{name: C, value: $(B)}]"}
gateway: {extraEnv: [{name: D, value: d}]}
storage: {backend: gcs}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range renderGatewayPod(t, helm, chartWithoutDependencies(t), file).Containers[0].Env {
		if slices.Contains([]string{"A", "B", "C", "D", "MAX", "POSEIDON_DUMP_BUCKET", "POSEIDON_DUMP_PREFIX"}, e.Name) {
			got = append(got, e.Name)
		}
	}
	if want := "POSEIDON_DUMP_BUCKET POSEIDON_DUMP_PREFIX MAX A B C D"; strings.Join(got, " ") != want {
		t.Errorf("env order = %v, want %s", got, want)
	}
}

// A rendered hooksTemplate is held to the hook schema, one representation per hook key, and a chart re-versioned
// at a release tag renders only that release's gateway pin.
func TestTheChartRefusals(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm unavailable")
	}
	chart := chartWithoutDependencies(t)
	for _, tc := range []struct {
		name   string
		values string
		want   string // "" renders
	}{
		{"a volume with a source the schema admits", `modules: {sample: {enabled: true, hooksTemplate: "volumes: [{name: d, emptyDir: {}}]"}}`, ""},
		{"a hostPath volume", `modules: {sample: {enabled: true, hooksTemplate: "volumes: [{name: d, hostPath: {path: /}}]"}}`,
			`modules.sample.hooksTemplate: volumes[0]: unknown key "hostPath"`},
		{"an egress rule with no peer", `modules: {sample: {enabled: true, hooksTemplate: "sessionExtraEgress: [{to: []}]"}}`,
			"modules.sample.hooksTemplate: sessionExtraEgress[0].to: has 0 items, want at least 1"},
		{"a relative ingress path", `modules: {sample: {enabled: true, hooksTemplate: "externalPaths: [feed]"}}`,
			`modules.sample.hooksTemplate: externalPaths[0]: "feed" does not match`},
		{"a key that is no hook", `modules: {sample: {enabled: true, hooksTemplate: "vesselImage: true"}}`,
			`modules.sample.hooksTemplate: (root): unknown key "vesselImage"`},
		{"a hook rendered and written by hand", `modules: {sample: {enabled: true, volumes: [], hooksTemplate: "volumes: [{name: d, emptyDir: {}}]"}}`,
			"modules.sample.volumes is both rendered by hooksTemplate and written by hand"},
		{"a template that renders no YAML", `modules: {sample: {enabled: true, hooksTemplate: "env: ["}}`,
			"modules.sample.hooksTemplate: error converting YAML"},
		{"a template beside a core module's own hooks", `modules: {dump: {enabled: true, bucket: b, prefix: "", hooksTemplate: "env: [{name: POSEIDON_DUMP_PREFIX, value: x}]"}}
storage: {backend: gcs}`, "POSEIDON_DUMP_PREFIX has two values, one in core's files/hooks/dump.yaml and one in modules.dump.hooksTemplate"},
		{"a value beside a core module's own hook", `modules: {dump: {enabled: true, bucket: b, prefix: "", env: [{name: POSEIDON_DUMP_PREFIX, value: x}]}}
storage: {backend: gcs}`, "one in core's files/hooks/dump.yaml and one in modules.dump.env"},
		{"a hook's vessel variable against the deployment's", `vessel: {extraEnv: [{name: A, value: "1"}]}
modules: {sample: {enabled: true, hooksTemplate: "vessel: {env: [{name: A, value: x}]}"}}`,
			"one in vessel.extraEnv and one in modules.sample.hooksTemplate"},
		{"a setting against a hook's init env", settingsValues + `
  sample: {enabled: true, quotas: {max: 3}, hooksTemplate: "init: {command: [/x], env: [{name: MAX, value: \"4\"}]}"}`,
			"one in the settings of modules.sample and one in modules.sample.hooksTemplate"},
		{"two values for a vessel variable of one module", `modules: {sample: {enabled: true, vessel: {env: [{name: A, value: "1"}]}, hooksTemplate: "vessel: {env: [{name: A, value: x}]}"}}`,
			"A has two values, one in modules.sample.hooksTemplate and one in modules.sample.vessel.env"},
		{"a core module's rendered hooks beside the same hooks by hand", `ingress: {external: {enabled: true, host: x.example}}
modules:
  openrouter: {enabled: true, vessel: {env: [{name: A, value: "1"}]}, providers: [{id: v, baseURL: "http://v", models: [{id: m}]}]}
  dump: {enabled: true, bucket: b, publicLinkURL: "https://x.example/dump/_share", externalExactPaths: [/dump/_share, /x]}
storage: {backend: gcs}`, ""},
		{"a disabled module's broken template", `modules: {sample: {enabled: false, hooksTemplate: "env: ["}}`, ""},
		{"the release's own gateway pin", `global: {requireChartTag: true}
images: {gateway: {repository: g, tag: latest}}`, ""},
		{"no gateway pin", `global: {requireChartTag: true}`, "pin images.gateway.tag"},
		{"only a global tag", `global: {requireChartTag: true, imageTag: latest}`, "pin images.gateway.tag"},
		{"a hook of the wrong type", `modules: {sample: {enabled: true, hooksTemplate: "volumes: {name: d}"}}`,
			"modules.sample.hooksTemplate: volumes: is object, want array"},
		{"a volume missing its name", `modules: {sample: {enabled: true, hooksTemplate: "volumes: [{emptyDir: {}}]"}}`,
			`volumes[0]: lacks required key "name"`},
		{"an egress peer with no selector", `modules: {sample: {enabled: true, hooksTemplate: "sessionExtraEgress: [{to: [{}]}]"}}`,
			"sessionExtraEgress[0].to[0]: has 0 keys, want at least 1"},
		{"a volume with two sources", `modules: {sample: {enabled: true, hooksTemplate: "volumes: [{name: d, emptyDir: {}, secret: {}}]"}}`,
			"volumes[0]: has 3 keys, want at most 2"},
		{"the release's pins beside an org image on its own tag", `global: {requireChartTag: true}
images: {gateway: {tag: latest}, operator: {tag: latest}, vessel: {tag: v9}}`, ""},
		{"an operator pin of another release", `global: {requireChartTag: true}
images: {gateway: {tag: latest}, operator: {tag: v1.0.0}}`, "images.operator.tag v1.0.0 is not this chart's release latest"},
		{"an older global tag under the gateway's pin", `global: {requireChartTag: true, imageTag: v1.0.0}
images: {gateway: {tag: latest}}`, "global.imageTag v1.0.0 is not this chart's release latest"},
		{"a module without the one it requires", `modules: {requires: {sample: [claude]}, sample: {enabled: true}, claude: {enabled: false}}`,
			"modules.sample is on but requires modules.claude, which is off"},
		{"a module with the one it requires", `modules: {requires: {sample: [claude]}, sample: {enabled: true}, claude: {enabled: true}}`, ""},
		{"a misspelt key in an env entry", `modules: {sample: {enabled: true, vessel: {env: [{name: A, vale: "1"}]}}}`, "'vale'"},
		{"a misspelt key in the gateway's extra env", `gateway: {extraEnv: [{name: A, vale: "1"}]}`, "'vale'"},
		{"a misspelt key in a rendered env entry", `modules: {sample: {enabled: true, hooksTemplate: "vessel: {env: [{name: A, vale: x}]}"}}`,
			`vessel.env[0]: unknown key "vale"`},
		{"an env entry with a value and a source", `modules: {sample: {enabled: true, hooksTemplate: "env: [{name: A, value: x, valueFrom: {fieldRef: {fieldPath: p}}}]"}}`,
			"env[0]: has 3 keys, want at most 2"},
		{"an env source with a prefix alone", `modules: {sample: {enabled: true, hooksTemplate: "envFrom: [{prefix: A_}]"}}`,
			"envFrom[0]: needs exactly one of configMapRef, secretRef"},
		{"an env source with both kinds", `modules: {sample: {enabled: true, envFrom: [{secretRef: {name: s}, configMapRef: {name: c}}]}}`, "oneOf"},
		{"an env source of no kind", `modules: {sample: {enabled: true, hooksTemplate: "envFrom: [{secret: {name: s}}]"}}`,
			`envFrom[0]: unknown key "secret"`},
		{"the chart's own variable set again", `gateway: {defaultHarness: claude}
modules: {claude: {enabled: true}, sample: {enabled: true, env: [{name: POSEIDON_DEFAULT_HARNESS, value: x}]}}`,
			"POSEIDON_DEFAULT_HARNESS is set twice in the gateway container's env"},
		{"the operator's own variable set again", `modules: {sample: {enabled: true, operator: {env: [{name: POSEIDON_RUNNER_MODE, value: x}]}}}`,
			"POSEIDON_RUNNER_MODE is set twice in the manager container's env"},
		{"a vessel variable set by two hooks", `vessel: {extraEnv: [{name: A, value: "1"}]}
modules: {sample: {enabled: true, vessel: {env: [{name: A, value: "2"}]}}}`, "A has two values, one in vessel.extraEnv and one in modules.sample.vessel.env"},
		{"two values for one variable", settingsValues + `
  sample: {enabled: true, quotas: {max: 3}, env: [{name: MAX, value: "4"}]}`,
			"MAX has two values, one in the settings of modules.sample and one in modules.sample.env"},
		{"a hook and a setting that differ", settingsValues + `
  sample: {enabled: true, quotas: {max: 3}, hooksTemplate: "env: [{name: MAX, value: \"4\"}]"}`,
			"one in the settings of modules.sample and one in modules.sample.hooksTemplate"},
		{"two modules with two values", `modules: {notes: {enabled: true, env: [{name: A, value: "1"}]}, sample: {enabled: true, env: [{name: A, value: "2"}]}}`,
			"A has two values, one in modules.notes.env and one in modules.sample.env"},
		{"a setting of the wrong type", settingsValues + `
  sample: {enabled: true, quotas: {max: many}}`, "modules.sample: quotas.max: is string, want integer"},
		{"a number where JSON is wanted", settingsValues + `
  sample: {enabled: true, tolerations: 5}`, "modules.sample: tolerations: is number, want object or array"},
		{"a Secret whose key is missing", settingsValues + `
  sample: {enabled: true, secretName: s}`, "modules.sample.tokenKey is required once modules.sample.secretName is set"},
		{"another release's gateway pin", `global: {requireChartTag: true}
images: {gateway: {repository: g, tag: "2026.01.01.0000-abc"}}`,
			"images.gateway.tag 2026.01.01.0000-abc is not this chart's release latest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "values.yaml")
			if err := os.WriteFile(file, []byte(tc.values+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file}, requiredChartValues...)...)
			cmd.Stderr = &stderr
			_, err := cmd.Output()
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("render failed: %s", stderr.String())
			case tc.want != "" && (err == nil || !strings.Contains(stderr.String(), tc.want)):
				t.Fatalf("render = %v %s, want an error containing %q", err, stderr.String(), tc.want)
			}
		})
	}
}
