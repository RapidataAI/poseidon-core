package controller

import (
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Which env each provider/harness/model gets: the entrypoint boots a
// daemon or nothing from it, and pod-execs see only PodSpec env, not exports.
func TestProviderEnv(t *testing.T) {
	proxyEnv := []string{"POSEIDON_PROVIDER", "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_MAX_CONTEXT_TOKENS"}
	for _, tc := range []struct {
		name     string
		provider poseidonv1alpha1.VesselProvider
		harness  poseidonv1alpha1.VesselHarness
		model    string
		want     map[string]string
		absent   []string
	}{
		{
			// A pinned window would override the one Claude Code derives for claude-* ids.
			name: "default claude vessel gets no routing env", harness: "claude",
			want:   map[string]string{"POSEIDON_HARNESS": "claude"},
			absent: []string{"POSEIDON_PROVIDER", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_MAX_CONTEXT_TOKENS"},
		},
		{
			name: "an installed harness gets its own pod env", harness: "fake-cli",
			model:  "openrouter/z-ai/glm-5.3",
			want:   map[string]string{"POSEIDON_HARNESS": "fake-cli", "FAKE_HOME": "/data/.fake"},
			absent: proxyEnv,
		},
		{
			name: "a harness this operator does not install gets its boot signal and nothing else", harness: "acme-cli",
			want:   map[string]string{"POSEIDON_HARNESS": "acme-cli"},
			absent: append([]string{"FAKE_HOME"}, proxyEnv...),
		},
		{
			// The entrypoint maps OPENROUTER_API_KEY into the token; catalog windows vary per model.
			name: "openrouter model under Claude Code", harness: "claude",
			model:  "openrouter/z-ai/glm-5.3",
			want:   map[string]string{"POSEIDON_PROVIDER": "openrouter", "ANTHROPIC_BASE_URL": "https://openrouter.ai/api"},
			absent: []string{"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_MAX_CONTEXT_TOKENS"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{}
			v.Name = "session-provider"
			v.Spec.Provider, v.Spec.Harness, v.Spec.Model = tc.provider, tc.harness, tc.model
			pod := (&VesselReconciler{}).buildCliPodFor(v, "")
			for key, want := range tc.want {
				if got, ok := podEnvValue(pod, key); !ok || got != want {
					t.Errorf("%s = (%q, %v), want (%q, true)", key, got, ok, want)
				}
			}
			for _, key := range tc.absent {
				if got, ok := podEnvValue(pod, key); ok {
					t.Errorf("must not carry %s=%q", key, got)
				}
			}
		})
	}
}

// The delivery path resolves the harness from spec.harness, and never drives an id it does not
// know with another harness's scripts.
func TestVesselHarnessResolution(t *testing.T) {
	for _, tc := range []struct {
		harness poseidonv1alpha1.VesselHarness
		want    string
	}{
		{"claude", "claude"},
		{"fake-cli", "fake-cli"},
		{"acme-cli", ""},
		{"", ""},
	} {
		v := &poseidonv1alpha1.Vessel{}
		v.Spec.Harness = tc.harness
		h, err := vesselHarness(v)
		if tc.want == "" {
			if !isErrHarnessUnknown(err) {
				t.Errorf("%q: err = %v, want errHarnessUnknown", tc.harness, err)
			}
			continue
		}
		if err != nil || h.Name() != tc.want {
			t.Errorf("%q: harness = %v (%v), want %s", tc.harness, h, err, tc.want)
		}
	}
}
