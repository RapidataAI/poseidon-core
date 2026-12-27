package vesselspec

import (
	"slices"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func TestParseAgentMode(t *testing.T) {
	for in, want := range map[string]poseidonv1alpha1.VesselAgentMode{
		"":       poseidonv1alpha1.VesselAgentModeBuild,
		"build":  poseidonv1alpha1.VesselAgentModeBuild,
		" Plan ": poseidonv1alpha1.VesselAgentModePlan,
	} {
		got, err := ParseAgentMode(in)
		if err != nil || got != want {
			t.Errorf("ParseAgentMode(%q) = %q, %v — want %q", in, got, err, want)
		}
	}
	if _, err := ParseAgentMode("yolo"); err == nil {
		t.Error("ParseAgentMode(yolo) should fail")
	}
}

func TestNewDefaults(t *testing.T) {
	d := Defaults{
		Namespace: "poseidon",
		Image:     "vessel:test",
		CredentialRefs: []poseidonv1alpha1.CredentialRef{
			{SecretRef: "shared"},
		},
	}
	v := New(d, Options{
		Name: "session-x",
	})

	if v.Namespace != "poseidon" || v.Name != "session-x" {
		t.Errorf("identity = %s/%s", v.Namespace, v.Name)
	}
	if v.Spec.AgentMode != poseidonv1alpha1.VesselAgentModeBuild {
		t.Errorf("AgentMode = %q, want build default", v.Spec.AgentMode)
	}
	if v.Spec.TimeoutMinutes != DefaultTimeoutMinutes {
		t.Errorf("TimeoutMinutes = %d, want %d", v.Spec.TimeoutMinutes, DefaultTimeoutMinutes)
	}
	if v.Spec.Storage == nil || v.Spec.Storage.Size != DefaultStorageSize {
		t.Errorf("Storage = %+v, want %s", v.Spec.Storage, DefaultStorageSize)
	}
	if len(v.Spec.CredentialRefs) != 1 || v.Spec.CredentialRefs[0].SecretRef != "shared" {
		t.Errorf("CredentialRefs = %+v, want defaults inherited", v.Spec.CredentialRefs)
	}
	if v.Spec.Image != "vessel:test" {
		t.Errorf("Image = %q", v.Spec.Image)
	}
	// An unset effort launches with no --effort flag; no traceparent means no annotation.
	if v.Spec.Effort != "" {
		t.Errorf("Effort = %q, want empty (model's own default)", v.Spec.Effort)
	}
	if _, ok := v.Annotations[TraceparentAnnotation]; ok {
		t.Errorf("%s must be absent when no traceparent is supplied", TraceparentAnnotation)
	}
	if v.Annotations[StartupAnnotation] != StartupPending {
		t.Error("the startup annotation must still be stamped")
	}
	// The operator attaches the write-run sidecar only for spec.runnerEnabled, from Defaults alone.
	if v.Spec.RunnerEnabled || v.Spec.Snapshot != nil {
		t.Errorf("runnerEnabled=%v snapshot=%+v, want neither", v.Spec.RunnerEnabled, v.Spec.Snapshot)
	}
}

func TestNewOverrides(t *testing.T) {
	d := Defaults{
		Namespace:      "poseidon",
		Image:          "vessel:test",
		CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: "shared"}},
		StorageSize:    "8Gi",
		TimeoutMinutes: 45,
		RunnerEnabled:  true,
	}
	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	snapshot := &poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{{Name: "org/example"}}}
	v := New(d, Options{
		Name:           "cli-riley-ab12",
		AgentMode:      poseidonv1alpha1.VesselAgentModePlan,
		StorageSize:    "20Gi",
		TimeoutMinutes: 30,
		CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: "shared"}, {SecretRef: "user-x"}},
		Labels:         map[string]string{"poseidon.codes/source": "cli"},
		Repos:          []poseidonv1alpha1.RepoRef{{URL: "https://github.com/x/y"}},
		Effort:         poseidonv1alpha1.VesselEffortHigh,
		Traceparent:    traceparent,
		Snapshot:       snapshot,
	})

	if v.Spec.TimeoutMinutes != 30 || v.Spec.Storage.Size != "20Gi" {
		t.Errorf("overrides not applied: timeout=%d storage=%s", v.Spec.TimeoutMinutes, v.Spec.Storage.Size)
	}
	if v.Spec.AgentMode != poseidonv1alpha1.VesselAgentModePlan {
		t.Errorf("AgentMode override not applied: %q", v.Spec.AgentMode)
	}
	if len(v.Spec.CredentialRefs) != 2 {
		t.Errorf("CredentialRefs override not applied: %+v", v.Spec.CredentialRefs)
	}
	if v.Labels["poseidon.codes/source"] != "cli" {
		t.Errorf("labels not applied: %+v", v.Labels)
	}
	if len(v.Spec.Repos) != 1 {
		t.Errorf("repos not applied: %+v", v.Spec.Repos)
	}
	if v.Spec.Effort != poseidonv1alpha1.VesselEffortHigh || !v.Spec.RunnerEnabled {
		t.Errorf("effort=%q runnerEnabled=%v", v.Spec.Effort, v.Spec.RunnerEnabled)
	}
	if got := v.Annotations[TraceparentAnnotation]; got != traceparent {
		t.Errorf("%s = %q, want %q", TraceparentAnnotation, got, traceparent)
	}
	if v.Spec.Snapshot.Image != "vessel:test" || snapshot.Image != "" {
		t.Errorf("snapshot image = %q (input mutated: %q)", v.Spec.Snapshot.Image, snapshot.Image)
	}
}

// A deployment without session subdomains requests nothing; otherwise its configured dev stack, if any.
func TestExposures(t *testing.T) {
	for _, tc := range []struct {
		name, base, devStack string
		want                 []string
		err                  bool
	}{
		{"no base domain", "", `[{"name":"x","port":4000}]`, nil, false},
		{"unset dev stack", "s.example", "", nil, false},
		{"empty dev stack", "s.example", "[]", nil, false},
		{"own dev stack", "s.example", `[{"name":"web","port":4000},{"name":"web","port":4001}]`, []string{"web"}, false},
		{"a module's name", "s.example", `[{"name":"recording","port":9000}]`, nil, true},
		{"reserved port", "s.example", `[{"name":"alt","port":8931}]`, nil, true},
		{"reserved prefix", "s.example", `[{"name":"ves-1","port":4000}]`, nil, true},
		{"bad json", "s.example", "{", nil, true},
	} {
		got, err := Exposures(tc.base, tc.devStack)
		var names []string
		for _, p := range got {
			names = append(names, p.Name)
		}
		if (err != nil) != tc.err || !slices.Equal(names, tc.want) {
			t.Errorf("%s: Exposures = %v, %v; want %v (err %v)", tc.name, names, err, tc.want, tc.err)
		}
	}
}
