package controller

import (
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// Every agent pod gets the managed org Secret, and a Vessel naming a since-retired Secret still wakes.
func TestBuildEnvFromIsOptionalAndCarriesOrgSecrets(t *testing.T) {
	v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{CredentialRefs: []poseidonv1alpha1.CredentialRef{
		{SecretRef: "poseidon-credentials"},
		{SecretRef: "poseidon-metrics-credentials"},
		{SecretRef: "poseidon-user-x", EnvMapping: map[string]string{"t": "CLAUDE_CODE_OAUTH_TOKEN"}},
	}}}
	got := (&VesselReconciler{Pod: VesselPodConfig{OrgEnvSecret: "poseidon-org-env"}}).buildEnvFrom(v)
	if len(got) != 3 || got[0].SecretRef.Name != "poseidon-org-env" {
		t.Fatalf("envFrom = %+v", got)
	}
	for _, e := range got {
		if e.SecretRef.Optional == nil || !*e.SecretRef.Optional {
			t.Errorf("%s is not optional", e.SecretRef.Name)
		}
	}
}

// A profiled vessel gets neither the org Secret nor a Kubernetes token, and labels the egress policy reads.
func TestAProfiledPodGetsNoOrgSecretsOrToken(t *testing.T) {
	v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Profile: "research-readonly"}}
	r := &VesselReconciler{Pod: VesselPodConfig{OrgEnvSecret: "poseidon-org-env"}}
	if got := r.buildEnvFrom(v); len(got) != 0 {
		t.Fatalf("envFrom = %+v; want none", got)
	}
	if v.Spec.DindEnabled() {
		t.Error("a profiled vessel gets Docker")
	}
	if l := r.podLabels(v); l[vesselspec.LabelProfile] != v.Spec.Profile || l[vesselspec.LabelWeb] != "false" {
		t.Errorf("labels = %v; want the profile and web=false", l)
	}
}

// A deployment without extraEnv or a VCS host leaves their env off;
// forbidden and operator-owned names in extraEnv are rejected, and runnerSidecar never gets extraEnv.
func TestDeploymentEnvOnlyWhenConfigured(t *testing.T) {
	for _, tc := range []struct {
		r        *VesselReconciler
		existing []corev1.EnvVar
		want     map[string]string
	}{
		{&VesselReconciler{}, nil, map[string]string{}},
		{
			&VesselReconciler{
				Pod: VesselPodConfig{
					VCSHost:             "gitlab.example.com",
					VCSDefaultNamespace: "acme/platform",
					ExtraEnv: []corev1.EnvVar{
						{Name: "EXAMPLE_ENVS", Value: "prod,test"},
						{Name: "OPENCODE_PROVIDER_KEY_LOCAL", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "llm"}, Key: "api-key"}}},
						{Name: "PATH", Value: "/evil"},
						{Name: "POSEIDON_AUTH_TOKEN", Value: "stolen"},
						{Name: "POSEIDON_VCS_HOST", Value: "evil.test"},
						{Name: "POSEIDON_VCS_DEFAULT_NAMESPACE", Value: "evil-org"},
						{Name: "POSEIDON_OWNER_ID", Value: "evil-user"},
						{Name: "POSEIDON_VCS_LOGIN", Value: "evil"},
						{Name: "POSEIDON_VCS_COAUTHOR_EMAIL", Value: "evil@example.com"},
						{Name: "POSEIDON_COAUTHOR_FILE", Value: "/dev/null"},
						{Name: "LD_PRELOAD", Value: "/evil.so"},
						{Name: "SSL_CERT_FILE", Value: "/evil.crt"},
						{Name: "OPERATOR_SET", Value: "shadowed"},
					},
				},
			},
			[]corev1.EnvVar{{Name: "OPERATOR_SET", Value: "original"}},
			map[string]string{
				"POSEIDON_VCS_HOST":              "gitlab.example.com",
				"POSEIDON_VCS_DEFAULT_NAMESPACE": "acme/platform",
				"EXAMPLE_ENVS":                   "prod,test",
				"OPENCODE_PROVIDER_KEY_LOCAL":    "secret:llm/api-key",
			},
		},
	} {
		got := map[string]string{}
		for _, e := range tc.r.deploymentEnv(tc.existing) {
			got[e.Name] = e.Value
			if ref := e.ValueFrom; ref != nil && ref.SecretKeyRef != nil {
				got[e.Name] = "secret:" + ref.SecretKeyRef.Name + "/" + ref.SecretKeyRef.Key
			}
		}
		if !maps.Equal(got, tc.want) {
			t.Errorf("deploymentEnv = %v; want %v", got, tc.want)
		}
	}

	// runnerSidecar must never receive ExtraEnv, and must receive configured connectors.
	conns := []runspec.Connector{{Name: "db", Binary: "/usr/local/bin/db-conn", ConfigMap: "db-cfg", MountPath: "/etc/db"}}
	sidecar := runnerSidecar(&poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{RunnerEnabled: true}}, "http://gw", conns)
	if sidecar == nil {
		t.Fatal("runnerSidecar = nil")
	}
	var hasConnEnv, hasExtra bool
	for _, e := range sidecar.Env {
		if e.Name == runspec.RunnerConnectorsEnv {
			hasConnEnv = true
		}
		if e.Name == "EXAMPLE_ENVS" {
			hasExtra = true
		}
	}
	if !hasConnEnv || hasExtra {
		t.Fatalf("runnerSidecar env hasConnEnv=%v hasExtra=%v", hasConnEnv, hasExtra)
	}
}
