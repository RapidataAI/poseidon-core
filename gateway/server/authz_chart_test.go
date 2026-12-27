package server

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func TestAuthzChartValues(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)

	t.Run("renders authz env vars from gateway.authz and gateway.oidc.groupsClaim", func(t *testing.T) {
		t.Parallel()
		docs := renderChart(t, helm, chart, valuesFile(t, map[string]any{
			"gateway": map[string]any{
				"authz": map[string]any{
					"admins":     []string{"a@example.com", "b@example.com"},
					"restricted": map[string]any{"write-runs.use": []string{"mongo-write"}},
				},
				"oidc": map[string]any{
					"enabled":     true,
					"issuerURL":   "https://auth.example.com",
					"groupsClaim": "realm_access.roles",
				},
			},
		}))
		gwPod := dig(docs["Deployment/poseidon/poseidon-gateway"], "spec", "template", "spec")
		env := map[string]string{}
		for _, e := range gwPod["containers"].([]any)[0].(map[string]any)["env"].([]any) {
			m := e.(map[string]any)
			if v, ok := m["value"].(string); ok {
				env[m["name"].(string)] = v
			}
		}
		if env["POSEIDON_ADMINS"] != "a@example.com,b@example.com" {
			t.Errorf("POSEIDON_ADMINS = %q, want a@example.com,b@example.com", env["POSEIDON_ADMINS"])
		}
		if env["POSEIDON_OIDC_GROUPS_CLAIM"] != "realm_access.roles" {
			t.Errorf("POSEIDON_OIDC_GROUPS_CLAIM = %q, want realm_access.roles", env["POSEIDON_OIDC_GROUPS_CLAIM"])
		}
		if env["POSEIDON_AUTHZ_RESTRICTED"] != `{"write-runs.use":["mongo-write"]}` {
			t.Errorf("POSEIDON_AUTHZ_RESTRICTED = %q", env["POSEIDON_AUTHZ_RESTRICTED"])
		}
	})

	t.Run("renders the roles admission webhook that fails closed", func(t *testing.T) {
		t.Parallel()
		docs := renderChart(t, helm, chart, valuesFile(t, map[string]any{
			"gateway": map[string]any{"authz": map[string]any{"webhook": map[string]any{"certManagerIssuer": "internal-ca"}}},
		}))
		vwc := docs["ValidatingWebhookConfiguration//poseidon-authz-poseidon"]
		if vwc == nil {
			t.Fatal("no ValidatingWebhookConfiguration rendered")
		}
		hook := vwc["webhooks"].([]any)[0].(map[string]any)
		if hook["failurePolicy"] != "Fail" {
			t.Errorf("failurePolicy = %v, want Fail", hook["failurePolicy"])
		}
		if docs["Certificate/poseidon/poseidon-gateway-webhook"] == nil {
			t.Error("no serving certificate for the webhook")
		}
	})

	for _, tc := range []struct {
		name   string
		values map[string]any
		fails  string
	}{
		{
			name: "webhook with both a cert-manager issuer and a caBundle",
			values: map[string]any{"gateway": map[string]any{"authz": map[string]any{
				"webhook": map[string]any{"certManagerIssuer": "ca", "caBundle": "Zm9v"}}}},
			fails: "set certManagerIssuer or caBundle, not both",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := valuesFile(t, tc.values)
			var stderr bytes.Buffer
			cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file}, requiredChartValues...)...)
			cmd.Stderr = &stderr
			if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), tc.fails) {
				t.Fatalf("render = %v %s, want failure containing %q", err, stderr.String(), tc.fails)
			}
		})
	}
}

func TestSharedPolicyChartValues(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	envVal := func(values map[string]any) string {
		docs := renderChart(t, helm, chart, valuesFile(t, values))
		gwPod := dig(docs["Deployment/poseidon/poseidon-gateway"], "spec", "template", "spec")
		for _, e := range gwPod["containers"].([]any)[0].(map[string]any)["env"].([]any) {
			if m := e.(map[string]any); m["name"] == "POSEIDON_SHARED_POLICY" {
				s, _ := m["value"].(string)
				return s
			}
		}
		return ""
	}
	for _, tc := range []struct {
		name   string
		values map[string]any
		want   string
	}{
		{"omitted defaults to unset env", map[string]any{}, ""},
		{"explicit ceiling and defaults", map[string]any{"sharedPolicy": map[string]any{
			"ceiling":  map[string]any{"org-repo-pr": true, "mcp:*": false},
			"defaults": map[string]any{"org-repo-pr": true},
		}}, `{"ceiling":{"mcp:*":false,"org-repo-pr":true},"defaults":{"org-repo-pr":true}}`},
		{"explicit empty defaults preserved", map[string]any{"sharedPolicy": map[string]any{
			"ceiling":  map[string]any{"message": true},
			"defaults": map[string]any{},
		}}, `{"ceiling":{"message":true},"defaults":{}}`},
		{"explicit empty ceiling denies all", map[string]any{"sharedPolicy": map[string]any{
			"ceiling": map[string]any{},
		}}, `{"ceiling":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := envVal(tc.values); got != tc.want {
				t.Fatalf("POSEIDON_SHARED_POLICY = %q, want %q", got, tc.want)
			}
		})
	}
}
