package server

import (
	"bytes"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// At its defaults the chart renders every object secrets.mode and ingress.provider gate exactly as before
// they existed (the golden is main's render); existing + generic renders no External Secrets or GKE object.
// -update rewrites the golden from the chart as it stands: only for an intended change to the default render.
func TestTheChartRendersWithoutESOOrGKE(t *testing.T) {
	if !*updateGolden {
		t.Parallel()
	}
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	raw, err := os.ReadFile(filepath.Join("testdata", "cloud-neutral.values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "cloud-neutral.golden.yaml")
	gkeOnly := []string{"kind: ExternalSecret", "kind: SecretStore", "kind: ClusterSecretStore", "kind: FrontendConfig",
		"kind: BackendConfig", "iam.gke.io", "ingress.class: gce", "cloud.google.com/neg", "networking.gke.io", "global-static-ip-name"}
	generic := map[string]any{
		"secrets": map[string]any{"mode": "existing"},
		"ingress": map[string]any{"provider": "generic", "external": map[string]any{"className": "nginx",
			"annotations": map[string]any{"example.com/redirect": "true"}}},
		"gateway": map[string]any{"oidc": map[string]any{"cookieSecretRemoteKey": ""}},
	}
	gke := map[string]any{
		"global":  map[string]any{"podLabels": map[string]any{"example.com/log-export": "filelog"}},
		"secrets": map[string]any{"mode": "external-secrets"},
		"ingress": map[string]any{"provider": "gke"},
	}
	if *updateGolden {
		var fixture map[string]any
		if err := yaml.Unmarshal(raw, &fixture); err != nil {
			t.Fatal(err)
		}
		mergeValues(fixture, gke)
		if err := os.WriteFile(golden, []byte(gatedObjects(helmTemplate(t, helm, chart, valuesFile(t, fixture)))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		toggles map[string]any
		generic bool // existing + generic: no gkeOnly string, the Ingress on className, the cookie read by Secret name
		fails   string
	}{
		{"gke + external-secrets", gke, false, ""},
		{"existing secrets on a generic cluster", generic, true, ""},
		{"an unknown secrets mode", map[string]any{"secrets": map[string]any{"mode": "vault"}},
			false, "external-secrets"},
		{"an unknown ingress provider", map[string]any{"ingress": map[string]any{"provider": "eks"}},
			false, "generic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var values map[string]any
			if err := yaml.Unmarshal(raw, &values); err != nil {
				t.Fatal(err)
			}
			mergeValues(values, tc.toggles)
			file := valuesFile(t, values)
			if tc.fails != "" {
				var stderr bytes.Buffer
				cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file}, requiredChartValues...)...)
				cmd.Stderr = &stderr
				if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), tc.fails) {
					t.Fatalf("render = %v %s, want it to fail with %q", err, stderr.String(), tc.fails)
				}
				return
			}
			out := helmTemplate(t, helm, chart, file)
			if !tc.generic {
				if got := gatedObjects(out); got != string(want) {
					t.Errorf("render differs from %s; -update shows how", golden)
				}
				return
			}
			for _, s := range gkeOnly {
				if strings.Contains(out, s) {
					t.Errorf("render contains %q", s)
				}
			}
			docs := parseChartDocs(t, []byte(out))
			ingress := docs["Ingress/poseidon/poseidon-external-ingress"]
			if dig(ingress, "metadata", "annotations")["example.com/redirect"] != "true" {
				t.Errorf("ingress.external.annotations missing from the Ingress")
			}
			if got, _ := dig(ingress, "spec")["ingressClassName"].(string); got != "nginx" {
				t.Errorf("ingressClassName = %q, want nginx", got)
			}
			cookie := false
			gwPod := dig(docs["Deployment/poseidon/poseidon-gateway"], "spec", "template", "spec")
			for _, e := range gwPod["containers"].([]any)[0].(map[string]any)["env"].([]any) {
				cookie = cookie || e.(map[string]any)["name"] == "OIDC_COOKIE_SECRET"
			}
			if !cookie {
				t.Errorf("OIDC_COOKIE_SECRET is not read from the Secret cookieSecretName names")
			}
			lint := exec.Command(helm, append([]string{"lint", chart, "-f", file}, requiredChartValues...)...)
			if out, err := lint.CombinedOutput(); err != nil {
				t.Errorf("helm lint: %v\n%s", err, out)
			}
		})
	}
}

var updateGolden = flag.Bool("update", false, "rewrite testdata/cloud-neutral.golden.yaml")

// gatedObjects keeps the documents of the templates the two toggles change; the gateway Deployment is left to
// a full render check, being too large and too often changed to pin.
func gatedObjects(render string) string {
	var kept []string
	for doc := range strings.SplitSeq(render, "---\n") {
		for _, p := range []string{"templates/secret-store.yaml", "templates/secrets/", "templates/gateway/external-ingress.yaml",
			"templates/gateway/service.yaml", "templates/gateway/serviceaccount.yaml", "templates/sessions/serviceaccount.yaml"} {
			if strings.HasPrefix(doc, "# Source: poseidon/"+p) {
				kept = append(kept, doc)
				break
			}
		}
	}
	return renderNoise.ReplaceAllString(strings.Join(kept, "---\n"), "")
}

// Neither the chart's version label, which changes every release, nor blank lines, which Helm 3 and 4
// emit differently, say anything about the render.
var renderNoise = regexp.MustCompile(`(?m)^(\s*helm\.sh/chart: .*|\s*)\n`)

func mergeValues(dst, src map[string]any) {
	for k, v := range src {
		sub, ok := v.(map[string]any)
		if have, isMap := dst[k].(map[string]any); ok && isMap {
			mergeValues(have, sub)
			continue
		}
		dst[k] = v
	}
}

func helmTemplate(t *testing.T, helm, chart, file string) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file}, requiredChartValues...)...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	return string(out)
}
